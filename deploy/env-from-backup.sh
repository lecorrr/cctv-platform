#!/bin/sh
# Gets .env out of a backup, for a server that has nothing but this repository, the folder with the backups and their
# password. "make restore" starts it when there is no .env.
set -eu
cd "$(dirname "$0")/.."
if [ -z "${BACKUP_FOLDER:-}" ] || [ -z "${BACKUP_PASSWORD:-}" ]; then
    echo "There is no .env here. It is in the backup, so say where that is: BACKUP_FOLDER=/mnt/backup BACKUP_PASSWORD=... make restore" >&2
    exit 1
fi
case "$BACKUP_FOLDER" in
    */*) volume=$BACKUP_FOLDER ;;
    *) volume=cctv-platform_$BACKUP_FOLDER ;;
esac
umask 077
trap 'rm -f .env.tmp' EXIT
RESTIC_PASSWORD=$BACKUP_PASSWORD docker run --rm --network none --user 65532:65532 --env RESTIC_PASSWORD \
    --volume "$volume:/backups:ro" "$(sed -n 's|^ *image: \(restic/restic:.*\)|\1|p' compose.yaml)" \
    --repo /backups --no-cache --no-lock dump "${SNAPSHOT:-latest}" /work/settings.env > .env.tmp
sed -i "s|^BACKUP_FOLDER=.*|BACKUP_FOLDER=$BACKUP_FOLDER|" .env.tmp
mv .env.tmp .env
echo "took .env out of the backup"
