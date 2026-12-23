#!/bin/sh
# Puts a backup in the place of what this installation has. SNAPSHOT names an older one than the newest, as "make
# backups" lists them. A new server needs its settings first: deploy/env-from-backup.sh for Docker Compose, and
# "install.sh --from-backup" for Kubernetes.
set -eu
cd "$(dirname "$0")/.."
. deploy/platform.sh
snapshot=${SNAPSHOT:-latest}

restic() { run restic "$@" < /dev/null; }
seconds() { echo "$(($(date +%s) - started)) seconds"; }

restic snapshots --compact "$snapshot"
if [ "${YES:-}" != 1 ]; then
    printf 'Put this backup in the place of everything that this installation has? [y/N] '
    read -r answer
    [ "$answer" = y ] || exit 1
fi
started=$(date +%s)

stop_services
# On a new server this makes the databases, with the roles that the backup names.
run setup < /dev/null
restic restore --quiet "$snapshot" --target / --include /work --include /videos
run postgres-client /scripts/load.sh < /dev/null
# The backup may be of an older version.
run setup < /dev/null
run ctl restore finish -snapshot "$snapshot" < /dev/null
start_services
echo "The platform is back after $(seconds). The detections follow, the newest day first."
run ctl restore detections < /dev/null
echo "Everything is back after $(seconds)."
run ctl audit verify < /dev/null
run ctl videos verify < /dev/null
