#!/bin/sh
# Takes the databases of the running demo away one by one, cuts the power, and checks what ARCHITECTURE.md promises
# for each case. At the end every detection must have arrived everywhere.
set -eu
cd "$(dirname "$0")/.."

compose() { docker compose --profile demo --progress quiet "$@"; }
opcli() { compose run --rm --no-TTY opcli "$@" 2>&1; }
status() { compose run --rm --no-TTY ctl status 2>/dev/null; }

search() { opcli search -reason "drill: does the search answer"; }
alert() { timeout 60 docker compose --profile demo --progress quiet run --rm --no-TTY opcli alerts -count 1 2>/dev/null; }

stream_grows() {
    before=$(status | awk 'NR == 1 { print $1 }')
    sleep 3
    after=$(status | awk 'NR == 1 { print $1 }')
    [ "$after" -gt "$before" ] && echo "from $before to $after"
}

# expect WHAT PATTERN COMMAND tries for a minute until the output of the command contains the pattern.
expect() {
    tries=1
    while :; do
        output=$("$3") || true
        if printf '%s' "$output" | grep -Eq "$2"; then
            echo "  ok  $1"
            return
        fi
        if [ "$tries" -ge 30 ]; then
            printf '  FAILED  %s\n' "$1" >&2
            printf '%s\n' "$output" | grep . | tail -n 3 >&2
            exit 1
        fi
        tries=$((tries + 1))
        sleep 2
    done
}

# Also after a failed check, nothing stays switched off.
trap 'compose up --detach --wait' EXIT
trap 'exit 130' INT TERM

echo "ClickHouse is away"
compose stop clickhouse
expect "searches say that a database is not available" "^opcli: 503" search
expect "reports are still stored" "^from" stream_grows
expect "alerts still come" "high|normal" alert
compose up --detach --wait clickhouse
expect "searches answer again" "detections" search

echo "Qdrant is away"
compose stop qdrant
expect "searches still answer" "detections" search
expect "alerts still come" "high|normal" alert
compose up --detach --wait qdrant

echo "PostgreSQL is away"
compose stop postgres
expect "the API says that a database is not available" "503" search
expect "reports are still stored" "^from" stream_grows
compose up --detach --wait postgres
expect "alerts come again" "high|normal" alert

echo "NATS is away"
compose stop nats
expect "searches still answer" "detections" search
compose up --detach --wait nats
expect "reports are stored again" "^from" stream_grows
expect "alerts come again" "high|normal" alert

echo "The power fails"
compose kill
compose up --detach --wait
expect "reports are stored again" "^from" stream_grows
expect "alerts come again" "high|normal" alert

echo "The traffic stops"
compose stop camsim
complete() {
    status | awk '
        { count[NR] = $1 }
        /wait/ && !/(, |^)0 wait/ { late = 1 }
        END { print (count[1] == count[2] && count[2] == count[3] && !late && count[5] == 0 ? "complete" : "incomplete") }'
}
expect "every detection arrived in ClickHouse and in Qdrant, and none became a dead letter" "^complete" complete
status
