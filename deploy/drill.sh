#!/bin/sh
# Takes the databases of the running demo away one by one, cuts the power, and checks what ARCHITECTURE.md promises
# for each case. At the end every detection must have arrived everywhere.
set -eu
cd "$(dirname "$0")/.."

compose() { docker compose --profile demo --progress quiet "$@"; }
opcli() { compose run --rm --no-TTY opcli "$@" < /dev/null 2>&1; }
status() { compose run --rm --no-TTY ctl status < /dev/null 2> /dev/null; }

search() { opcli search -reason "drill: does the search answer"; }
alert() { opcli alerts -count 1 -wait 20s; }
cameras() { opcli cameras; }
recorded() { cameras | awk '/recording/ { n++ } END { print n + 0, "recorded" }'; }
videos() { compose run --rm --no-TTY ctl videos verify < /dev/null 2>&1; }
package() {
    package=$(HOURS=1 deploy/support.sh 2> /dev/null | sed -n 's/^saved \([^,]*\),.*/\1/p')
    [ -s "$package" ] && rm "$package" && echo "$package"
}

stream_grows() {
    before=$(status | awk 'NR == 1 { print $1 }')
    sleep 3
    after=$(status | awk 'NR == 1 { print $1 }')
    [ "$after" -gt "$before" ] && echo "from $before to $after"
}

# expect WHAT PATTERN COMMAND tries for a minute until the output of the command contains the pattern.
expect() {
    printf '  %s ... ' "$1"
    deadline=$(($(date +%s) + 60))
    while :; do
        output=$("$3") || true
        if printf '%s' "$output" | grep -Eq "$2"; then
            echo "ok"
            return
        fi
        if [ "$(date +%s)" -ge "$deadline" ]; then
            echo "FAILED"
            printf '%s\n' "$output" | grep . | tail -n 3
            exit 1
        fi
        sleep 2
    done
}

# Also after a failed check, nothing stays switched off.
trap 'compose up --detach --wait' EXIT
trap 'exit 130' INT TERM

echo "This takes about three minutes."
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
expect "a package for the vendor can still be made" "^support-" package
compose up --detach --wait postgres
expect "alerts come again" "high|normal" alert

echo "NATS is away"
compose stop nats
expect "searches still answer" "detections" search
compose up --detach --wait nats
expect "reports are stored again" "^from" stream_grows
expect "alerts come again" "high|normal" alert

echo "The recording server is away"
compose stop mediamtx
expect "alerts still come" "high|normal" alert
expect "the cameras show as not recorded" "offline" cameras
compose up --detach --wait mediamtx
expect "all four are recorded again" "^4 recorded" recorded

echo "The cameras are away"
compose stop demo-cameras
expect "they show as not recorded" "offline" cameras
expect "alerts still come" "high|normal" alert
compose up --detach --wait demo-cameras
expect "all four are recorded again" "^4 recorded" recorded

echo "The power fails"
compose kill
compose up --detach --wait
expect "reports are stored again" "^from" stream_grows
expect "alerts come again" "high|normal" alert
expect "all four cameras are recorded again" "^4 recorded" recorded

echo "The traffic stops"
compose stop camsim
complete() {
    status | awk '
        { count[NR] = $1 }
        NR <= 5 && /wait/ && !/(, |^)0 wait/ { late = 1 }
        END { print (count[1] == count[2] && count[2] == count[3] && !late && count[5] == 0 ? "complete" : "incomplete") }'
}
expect "every detection arrived in ClickHouse and in Qdrant, and none became a dead letter" "^complete" complete
expect "the videos of the alerts are as they were stored" "as they were stored" videos
status
