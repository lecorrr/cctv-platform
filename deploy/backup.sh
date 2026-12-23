#!/bin/sh
# Makes an encrypted copy of what this installation cannot get back by itself: the users, the cameras, the watchlist,
# the alerts with their videos, the audit log, the detections, and .env with the passwords. What is the same as last
# time takes no room again. A line for "crontab -e", every night at three:
#   0 3 * * * cd /opt/cctv-platform && deploy/backup.sh
set -eu
cd "$(dirname "$0")/.."

run() { docker compose --progress quiet run --rm --no-TTY "$@"; }
restic() { run restic "$@" < /dev/null; }

exec 9> .backup.lock
if ! flock --nonblock 9; then
    echo "another backup is running" >&2
    exit 1
fi

if ! told=$(restic cat config 2>&1); then
    case "$told" in
        *"unable to open config file"*) restic init ;;
        *) echo "$told" >&2; exit 1 ;;
    esac
fi

# PostgreSQL comes first: what its records speak of is then in the parts that are copied after it.
run postgres-client /scripts/dump.sh < /dev/null
run ctl backup collect < .env
report=$(restic backup --quiet --json --host cctv-platform /work /videos)
printf '%s\n' "$report" | run ctl backup record

restic forget --quiet --host cctv-platform --keep-daily 7 --keep-weekly 5 --keep-monthly 12 --prune
# Every day another part is read back, so that a month finds a disk that forgets.
restic check --quiet --read-data-subset "$(date +%-d)/31"
restic snapshots --compact
