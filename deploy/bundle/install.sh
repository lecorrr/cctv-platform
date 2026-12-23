#!/bin/sh
# Installs the platform on a server without internet, or updates it. It runs as root in the unpacked bundle:
#   ./install.sh --check                      look whether this server is fit, and change nothing
#   ./install.sh                              install, or update what is there
#   ./install.sh --from-backup /mnt/backup    set up a new server in the place of one that was lost
#   ./install.sh --existing-cluster           the same with a Kubernetes of your own, which kubectl reaches from here
#                                             and whose registry has the images, see "registry" in values.yaml
# Its settings are in /etc/cctv-platform: secrets.env with the passwords, and values.yaml for everything else.
set -eu
cd "$(dirname "$0")"
etc=${ETC:-/etc/cctv-platform}
version=$(cat version)
versions=${HOME_FOLDER:-/opt/cctv-platform}
home=$versions/$version
check_only=
backup_folder=
bring_kubernetes=yes

fail() {
    echo "$1" >&2
    exit 1
}
ask() {
    printf '%s [y/N] ' "$1"
    read -r answer
    [ "$answer" = y ]
}

while [ $# -gt 0 ]; do
    case "$1" in
        --check) check_only=yes ;;
        --existing-cluster) bring_kubernetes= ;;
        --from-backup)
            shift
            backup_folder=${1:?--from-backup needs the folder with the backups}
            ;;
        *) fail "unknown: $1, see the first lines of this file" ;;
    esac
    shift
done

case "$(openssl version 2> /dev/null)" in
    "" | "OpenSSL 0."* | "OpenSSL 1."*) fail "This needs OpenSSL 3, and here is: $(openssl version 2>&1 || true)" ;;
esac
# Whose bundle is it? The key in it proves nothing, so the first time a person compares it, and later the server knows it.
key_of() { openssl pkey -pubin -in "$1" -outform DER | sha256sum | cut -c 1-32; }
openssl pkeyutl -verify -pubin -inkey vendor.pub -rawin -in SHA256SUMS -sigfile SHA256SUMS.sig > /dev/null 2>&1 ||
    fail "The signature of this bundle is wrong. Do not install it."
if [ -e "$etc/vendor.pub" ]; then
    cmp -s vendor.pub "$etc/vendor.pub" || fail "This bundle is signed with the key $(key_of vendor.pub), and the installed one was signed with $(key_of "$etc/vendor.pub"). Ask the vendor."
elif [ "${VENDOR_KEY:-}" != "$(key_of vendor.pub)" ]; then
    ask "This bundle is signed with the key $(key_of vendor.pub). Is that the key in your contract?" || exit 1
fi
echo "checking the files"
sha256sum --check --quiet SHA256SUMS || fail "This bundle is damaged. Copy it again."

problems=
problem() { problems="$problems  - $1
"; }
[ "$(uname -m)" = x86_64 ] || problem "The images are for x86_64, and this is $(uname -m)."
[ "$(awk '/^MemTotal/ { print int($2 / 1024) }' /proc/meminfo)" -ge 7000 ] || problem "It has less than 8 GB of memory."
# An update only brings new images. The disk of a server that has been running for a while is full of video on purpose.
room=20
[ ! -e "$etc/vendor.pub" ] || room=5
[ "$(df --output=avail --block-size=G /var/lib | tail -n 1 | tr -dc 0-9)" -ge "$room" ] || problem "Less than $room GB are free in /var/lib."
if [ -n "$bring_kubernetes" ]; then
    [ "$(id -u)" = 0 ] || problem "This has to run as root."
    command -v systemctl > /dev/null || problem "There is no systemd."
    # Without internet there is often no default route either, and then Kubernetes does not find its own address.
    [ -n "$(ip route show default)" ] ||
        problem "There is no default route. One to nowhere is enough: ip route add default dev INTERFACE, and the same in the network settings, for the next start."
    [ "$(getenforce 2> /dev/null || true)" != Enforcing ] || rpm --query k3s-selinux > /dev/null 2>&1 ||
        problem "SELinux is on, and it needs the package k3s-selinux, which is not in this bundle: https://docs.k3s.io/installation/airgap"
    # The networks of the pods and of the services. Without them nothing in the cluster reaches anything else.
    if ufw status 2> /dev/null | grep -q "^Status: active" && ! ufw status | grep -q 10.42.0.0/16; then
        problem "The firewall is on. Allow the cluster: ufw allow from 10.42.0.0/16 to any && ufw allow from 10.43.0.0/16 to any"
    fi
    if firewall-cmd --state > /dev/null 2>&1 && ! firewall-cmd --zone=trusted --list-sources | grep -q 10.42.0.0/16; then
        problem "The firewall is on. Allow the cluster: firewall-cmd --permanent --zone=trusted --add-source=10.42.0.0/16 --add-source=10.43.0.0/16 && firewall-cmd --reload"
    fi
    if ! systemctl is-active --quiet k3s; then
        for port in 80 443 6443; do
            [ -z "$(ss --no-header --listening --tcp "sport = :$port")" ] || problem "Something listens on port $port already."
        done
    fi
fi
[ -z "$problems" ] || fail "This server is not ready:
$problems"
echo "this server is fit"
[ -z "$check_only" ] || exit 0

install -d -m 700 "$etc"
rm -rf "$home"
install -d "$home/bin"
cp -R deploy .env.example chart.tgz version "$home/"
install -m 755 bin/helm "$home/bin/helm"
install -m 755 cctv "$home/cctv"
export HELM_QPS=50 HELM_BURST_LIMIT=200 PATH="$home/bin:/usr/local/bin:$PATH" PLATFORM=kubernetes SETTINGS="$etc/secrets.env" CHART="$home/chart.tgz"

if [ -n "$bring_kubernetes" ]; then
    export KUBECONFIG=/etc/rancher/k3s/k3s.yaml
    if [ ! -e /etc/rancher/k3s/config.yaml ]; then
        install -d /etc/rancher/k3s
        printf 'write-kubeconfig-mode: "0600"\nsecrets-encryption: true\n' > /etc/rancher/k3s/config.yaml
    fi
    # k3s takes every archive in this folder when it starts. The images of the version before stay, to go back to.
    folder=/var/lib/rancher/k3s/agent/images
    install -d "$folder"
    new=
    if ! cmp -s images/platform.tar.zst "$folder/platform.tar.zst"; then
        echo "copying the images"
        [ ! -e "$folder/platform.tar.zst" ] || mv "$folder/platform.tar.zst" "$folder/platform-before.tar.zst"
        cp images/platform.tar.zst "$folder/"
        new=yes
    fi
    if ! cmp -s k3s/k3s /usr/local/bin/k3s; then
        cp images/k3s.tar.zst "$folder/"
        install -m 755 k3s/k3s /usr/local/bin/k3s
        new=yes
    fi
    # The programs go on while Kubernetes starts again.
    if [ -n "$new" ] || ! systemctl is-active --quiet k3s; then
        echo "starting Kubernetes, $(cat k3s/version)"
        INSTALL_K3S_SKIP_DOWNLOAD=true INSTALL_K3S_FORCE_RESTART=true sh k3s/install.sh > "$etc/k3s.log" 2>&1 ||
            fail "Kubernetes does not start, see $etc/k3s.log and: journalctl -u k3s"
    fi
fi
tries=0
until kubectl get --raw /readyz > /dev/null 2>&1; do
    tries=$((tries + 1))
    [ "$tries" -lt 90 ] || fail "Kubernetes does not answer: $(kubectl get --raw /readyz 2>&1 | tail -n 1)"
    sleep 2
done

if [ -n "$backup_folder" ] && [ ! -e "$etc/secrets.env" ]; then
    [ -n "$bring_kubernetes" ] || fail "--from-backup needs the images here, so it does not work with --existing-cluster"
    [ "$(stat --format %u "$backup_folder")" = 65532 ] || fail "$backup_folder does not belong to the user 65532: chown -R 65532:65532 $backup_folder"
    # Kubernetes answers before it has loaded its images, and here one of them is needed at once.
    image=docker.io/$(tar -xzOf chart.tgz cctv-platform/values.yaml | sed -n 's/^ *restic: \(restic.*\)/\1/p')
    echo "loading the images"
    tries=0
    until k3s ctr images ls --quiet 2> /dev/null | grep -qxF "$image"; do
        tries=$((tries + 1))
        [ "$tries" -lt 300 ] || fail "Kubernetes has not loaded the images. This says why: journalctl -u k3s"
        sleep 2
    done
    printf 'The password of the backups: '
    [ ! -t 0 ] || stty -echo
    read -r password
    [ ! -t 0 ] || stty echo
    echo
    umask 077
    trap 'rm -f "$etc/restic.env" "$etc/secrets.env.new"' EXIT
    printf 'RESTIC_PASSWORD=%s\n' "$password" > "$etc/restic.env"
    k3s ctr run --rm --user 65532:65532 --env-file "$etc/restic.env" --mount "type=bind,src=$backup_folder,dst=/backups,options=rbind:ro" \
        "$image" "settings-$$" restic --repo /backups --no-cache --no-lock dump "${SNAPSHOT:-latest}" /work/settings.env > "$etc/secrets.env.new" ||
        fail "The passwords cannot be read from the backup."
    mv "$etc/secrets.env.new" "$etc/secrets.env"
    echo "took the passwords out of the backup"
fi
umask 077
ENV_FILE="$etc/secrets.env" PROJECT=none deploy/secrets.sh
if [ ! -e "$etc/values.yaml" ]; then
    cat > "$etc/values.yaml" <<YAML
# The settings of this installation. This shows all there are:
#   tar -xzOf $versions/current/chart.tgz cctv-platform/values.yaml
# After a change: ./install.sh again.

# The name under which operators and devices reach the platform, over HTTPS.
host: ""
# A secret with the certificate for it:
#   kubectl -n cctv create secret tls platform-tls --cert=FILE --key=FILE
tlsSecret: ""
# A folder on another disk or on a mounted network share, that belongs to the user 65532.
backupFolder: "$backup_folder"
YAML
fi

. deploy/platform.sh
echo "installing the platform $version, which takes some minutes"
kubectl create namespace cctv --dry-run=client --output yaml | kubectl apply --filename - > /dev/null
kubectl label --overwrite namespace cctv pod-security.kubernetes.io/enforce=restricted > /dev/null
if ! install_chart; then
    kube get pods
    fail "Not everything works yet. This says why: kubectl --namespace cctv describe pod NAME, and: kubectl --namespace cctv logs NAME"
fi

cp vendor.pub "$etc/vendor.pub"
# "cctv" and its scripts belong to the version that runs. The one before stays, to go back to.
before=$(readlink "$versions/current" || true)
ln -sfn "$version" "$versions/current"
for folder in "$versions"/*; do
    case "${folder##*/}" in current | "$version" | "$before") ;; *) rm -rf "$folder" ;; esac
done
if [ -n "$bring_kubernetes" ]; then
    ln -sf "$versions/current/cctv" /usr/local/bin/cctv
    cat > /etc/systemd/system/cctv-backup.service <<UNIT
[Unit]
Description=Backup of the video surveillance platform
After=k3s.service
[Service]
Type=oneshot
ExecStart=/usr/local/bin/cctv backup
UNIT
    cat > /etc/systemd/system/cctv-backup.timer <<UNIT
[Unit]
Description=Every night, or when the server is on again
[Timer]
OnCalendar=*-*-* 03:00
Persistent=true
[Install]
WantedBy=timers.target
UNIT
    systemctl daemon-reload
    systemctl enable --quiet --now cctv-backup.timer
fi
if [ -n "$backup_folder" ]; then
    YES=1 deploy/restore.sh
fi
cat <<TEXT

Done. "cctv status" says how it is doing, and "cctv" lists what the administrator can do.
Operators and devices need a name for it: see $etc/values.yaml.
Keep BACKUP_PASSWORD from $etc/secrets.env and a copy of the backups somewhere else.
TEXT
