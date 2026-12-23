# shellcheck shell=sh disable=SC2034,SC2154 # some names belong to deploy/platform.sh
# See deploy/platform.sh. The profile "*" has every service, also those that only run when somebody asks for them.
settings=.env

compose() { docker compose --progress quiet --profile '*' "$@"; }
is_demo() { grep -q '^DEMO_DEVICE_KEY=' .env; }

run() { compose run --rm --no-TTY "$@"; }
inside() { compose exec --no-TTY "$@"; }
programs() { compose ps --all --services; }
stop() { compose stop "$@"; }
start() { compose up --detach --wait "$@"; }
# shellcheck disable=SC2086 # one word for each service
stop_services() { compose stop $services camsim demo-cameras; }
# TRAFFIC=no leaves the simulator of the demo off, for whoever wants to count in peace.
start_services() {
    if is_demo && [ "${TRAFFIC:-}" != no ]; then
        docker compose --progress quiet --profile demo up --detach --wait
    else
        docker compose --progress quiet up --detach --wait
    fi
}
start_demo() { docker compose --profile demo up --detach --wait camsim demo-cameras; }
cut_the_power() { compose kill; }
log() { compose logs --no-color --no-log-prefix --timestamps --since "${2}h" "$1"; }
states() {
    compose ps --all
    # shellcheck disable=SC2046 # one word for each container
    docker inspect --format '{{.Name}} restarts={{.RestartCount}} oom={{.State.OOMKilled}} exit={{.State.ExitCode}} started={{.State.StartedAt}}' \
        $(compose ps --all --quiet)
}
# shellcheck disable=SC2046
load() { docker stats --no-stream $(compose ps --quiet); }
versions() { docker version && docker compose version; }
data_folder() { docker info --format '{{.DockerRootDir}}'; }
