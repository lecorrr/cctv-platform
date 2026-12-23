# shellcheck shell=sh disable=SC2034,SC2154 # some names belong to deploy/platform.sh
# See deploy/platform.sh. The administrator's programs run in the pod "toolbox". Functions with variables have their body
# in ( ), so that these stay their own.
settings=${SETTINGS:-/etc/cctv-platform/secrets.env}

kube() { kubectl --namespace "${NAMESPACE:-cctv}" "$@"; }
kind() {
    case "$1" in
        postgres | nats | clickhouse | qdrant | prometheus) echo "statefulset/$1" ;;
        *) echo "deployment/$1" ;;
    esac
}
secret() { kube get secret cctv-secrets --output "jsonpath={.data.$1}" | base64 -d; }

run() (
    name=$1
    shift
    case "$name" in
        ctl) set -- cctvctl "$@" ;;
        setup)
            name=ctl
            set -- cctvctl setup "$@"
            ;;
        postgres-client) set -- sh "$@" ;;
        restic) set -- restic "$@" ;;
        opcli)
            # This one comes from outside, as the operators do. It is for trying the platform out, and needs Docker here.
            docker run --rm --interactive --network host --env "LOGIN=${LOGIN:-olena}" --env "PASSWORD=$(secret DEMO_PASSWORD)" \
                --env "TZ=${TZ:-Europe/Kyiv}" --env "API_URL=http://$(kube get service api --output 'jsonpath={.spec.clusterIP}'):8080" \
                "$(kube get deployment api --output 'jsonpath={.spec.template.spec.containers[0].image}')" opcli "$@"
            exit
            ;;
    esac
    kube exec --stdin deployment/toolbox --container "$name" -- "$@"
)
inside() (
    name=$1
    shift
    kube exec --stdin "$(kind "$name")" -- "$@"
)
programs() {
    kube get pods --output 'jsonpath={range .items[*]}{.metadata.labels.app\.kubernetes\.io/name}{"\n"}{end}' | sort -u
}
stop() (
    for name in "$@"; do
        kube scale "$(kind "$name")" --replicas 0 > /dev/null
    done
    for name in "$@"; do
        kube wait pod --selector "app.kubernetes.io/name=$name" --for delete --timeout 90s > /dev/null
    done
)
start() (
    for name in "$@"; do
        kube scale "$(kind "$name")" --replicas 1 > /dev/null
    done
    for name in "$@"; do
        kube rollout status "$(kind "$name")" --timeout 5m > /dev/null
    done
)
demo() { kube get deployment camsim demo-cameras --ignore-not-found --output name | sed 's|.*/||'; }
# shellcheck disable=SC2046,SC2086 # one word for each service
stop_services() { stop $services $(demo); }
# shellcheck disable=SC2046,SC2086
start_services() { start postgres nats clickhouse qdrant $services $(demo); }
# The secret has the passwords of the settings, and nothing else of them.
make_secret() {
    grep -E '^[A-Z_]*(PASSWORD|KEY|SECRET)=' "$settings" |
        kube create secret generic cctv-secrets --from-env-file /dev/stdin --dry-run=client --output yaml | kube apply --filename - > /dev/null
}
# Installs the chart, or updates it, with values.yaml next to the settings, and with demo.yaml if there is a made-up site.
install_chart() (
    folder=$(dirname "$settings")
    set -- --values "$folder/values.yaml"
    [ ! -e "$folder/demo.yaml" ] || set -- "$@" --values "$folder/demo.yaml"
    make_secret && helm upgrade --install cctv "${CHART:-deploy/chart}" --namespace "${NAMESPACE:-cctv}" "$@" \
        --wait --wait-for-jobs --timeout 15m > /dev/null
)
start_demo() {
    printf 'demo:\n  enabled: true\n  cameras: "%s"\n' "$(sed -n 's/^DEMO_CAMERAS=//p' "$settings")" > "$(dirname "$settings")/demo.yaml"
    install_chart
}
cut_the_power() { kube delete pods --all --force --grace-period 0 > /dev/null 2>&1; }
log() { kube logs --selector "app.kubernetes.io/name=$1" --all-containers --timestamps --since "${2}h" --tail -1; }
states() {
    kube get pods --output wide
    kube get pods --output 'jsonpath={range .items[*].status.containerStatuses[*]}{.name} restarts={.restartCount} last={.lastState.terminated.reason}{"\n"}{end}'
    kube get events --sort-by .lastTimestamp
}
load() { kube top pods --containers; }
versions() { kubectl version && kubectl describe nodes; }
data_folder() { echo /var/lib/rancher/k3s; }
