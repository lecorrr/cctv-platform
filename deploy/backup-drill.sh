#!/bin/sh
# Loses the whole demo, databases, videos and passwords, and gets it back from nothing but the folder with the backups
# and their password. Then everything must be there that was there before.
set -eu
cd "$(dirname "$0")/.."

compose() { docker compose --profile demo --progress quiet "$@"; }
run() { compose run --rm --no-TTY "$@" < /dev/null; }
status() { run ctl status 2> /dev/null; }
fail() {
    echo "$1" >&2
    exit 1
}

grep -q '^DEMO_DEVICE_KEY=' .env 2> /dev/null || fail "Start the demo first: make demo"

inventory() {
    run postgres-client /scripts/inventory.sh "$records"
    # What the search databases have. The stream before them is not in a backup.
    status | sed -n 's/^\([0-9]*\) \(in ClickHouse\|vectors in Qdrant\).*/\2: \1/p'
    run ctl videos verify
}

echo "The traffic stops, and everything that is under way arrives."
compose stop camsim
deadline=$(($(date +%s) + 180))
until status | awk 'NR <= 5 && /wait/ && !/(, |^)0 wait/ || /still to come/ && !/ 0 still to come/ { late = 1 } END { exit late }'; do
    [ "$(date +%s)" -lt "$deadline" ] || fail "it does not arrive: $(status)"
    sleep 3
done
compose stop ingest indexer alerter recorder api centre uplink
records=$(run ctl audit verify | awk '{ print $1 }')
before=$(mktemp)
after=$(mktemp)
trap 'rm -f "$before" "$after"' EXIT
inventory > "$before"
deploy/backup.sh

echo "The server burns down. The backups were somewhere else."
folder=$(sed -n 's/^BACKUP_FOLDER=//p' .env)
password=$(sed -n 's/^BACKUP_PASSWORD=//p' .env)
compose --profile '*' down
docker volume ls --quiet --filter label=com.docker.compose.project=cctv-platform | grep -v _backups | xargs docker volume rm > /dev/null
mv .env .env.lost

BACKUP_FOLDER=$folder BACKUP_PASSWORD=$password YES=1 deploy/restore.sh
inventory > "$after"
diff "$before" "$after" || fail "It is not the same as before (<) any more (>)."
cat "$after"
rm .env.lost
echo "Everything is as it was. The demo goes on."
compose up --detach --wait
