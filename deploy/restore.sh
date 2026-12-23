#!/bin/sh
# Puts a backup in the place of what this installation has. On a new server that needs nothing but this repository, the
# folder with the backups and their password:
#   BACKUP_FOLDER=/mnt/backup BACKUP_PASSWORD=... make restore
# SNAPSHOT names an older backup than the newest, as "make backups" lists them.
set -eu
cd "$(dirname "$0")/.."
snapshot=${SNAPSHOT:-latest}

compose() { docker compose --progress quiet "$@"; }
run() { compose run --rm --no-TTY "$@"; }
restic() { run restic "$@" < /dev/null; }
seconds() { echo "$(($(date +%s) - started)) seconds"; }

if [ ! -e .env ]; then
    if [ -z "${BACKUP_FOLDER:-}" ] || [ -z "${BACKUP_PASSWORD:-}" ]; then
        echo "There is no .env here. It is in the backup, so say where that is: BACKUP_FOLDER=/mnt/backup BACKUP_PASSWORD=... make restore" >&2
        exit 1
    fi
    case "$BACKUP_FOLDER" in
        */*) volume=$BACKUP_FOLDER ;;
        *) volume=cctv-platform_$BACKUP_FOLDER ;;
    esac
    (
        umask 077
        RESTIC_PASSWORD=$BACKUP_PASSWORD docker run --rm --network none --user 65532:65532 --env RESTIC_PASSWORD \
            --volume "$volume:/backups:ro" "$(sed -n 's|^ *image: \(restic/restic:.*\)|\1|p' compose.yaml)" \
            --repo /backups --no-cache --no-lock dump "$snapshot" /work/settings.env > .env.tmp
    )
    sed -i "s|^BACKUP_FOLDER=.*|BACKUP_FOLDER=$BACKUP_FOLDER|" .env.tmp
    mv .env.tmp .env
fi
make --no-print-directory image

found=$(restic snapshots --compact "$snapshot")
echo "$found"
if [ "${YES:-}" != 1 ]; then
    printf 'Put this backup in the place of everything that this installation has? [y/N] '
    read -r answer
    [ "$answer" = y ] || exit 1
fi
started=$(date +%s)

# The services stop and the databases go on. On a new server this makes them, with the roles that the backup names.
compose --profile '*' stop
run setup < /dev/null
restic restore --quiet "$snapshot" --target / --include /work --include /videos
run postgres-client /scripts/load.sh < /dev/null
# The backup may be of an older version.
run setup < /dev/null
run ctl restore finish -snapshot "$snapshot" < /dev/null
compose up --detach --wait
echo "The platform is back after $(seconds). The detections follow, the newest day first."
run ctl restore detections < /dev/null
echo "Everything is back after $(seconds)."
run ctl audit verify < /dev/null
run ctl videos verify < /dev/null
