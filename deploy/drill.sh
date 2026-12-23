#!/bin/sh
# Takes the databases of the running demo away one by one, cuts the power, and checks what ARCHITECTURE.md promises
# for each case. At the end every detection must have arrived everywhere.
set -eu
cd "$(dirname "$0")/.."
. deploy/platform.sh

opcli() { run opcli "$@" < /dev/null 2>&1; }
status() { run ctl status < /dev/null 2> /dev/null; }

search() { opcli search -reason "drill: does the search answer"; }
alert() { opcli alerts -count 1 -wait 20s; }
cameras() { opcli cameras; }
recorded() { cameras | awk '/recording/ { n++ } END { print n + 0, "recorded" }'; }
videos() { run ctl videos verify < /dev/null 2>&1; }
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

# balance says how many detections more than the stream the two databases have, when nothing is under way. They may have
# more, because the stream forgets after three days and is not part of a backup. What must not change is how many.
balance() {
    status | awk '
        NR <= 5 { count[NR] = $1 }
        NR <= 5 && /wait/ && !/(, |^)0 wait/ { late = 1 }
        END { print (late || count[5] != 0 ? "not settled" : (count[2] - count[1]) " and " (count[3] - count[1])) }'
}

# Also after a failed check, nothing stays switched off.
trap start_services EXIT
trap 'exit 130' INT TERM

echo "This takes about three minutes."
stop camsim
expect "everything has arrived before it begins" "^-?[0-9]" balance
baseline=$(balance)
start camsim
echo "ClickHouse is away"
stop clickhouse
expect "searches say that a database is not available" "^opcli: 503" search
expect "reports are still stored" "^from" stream_grows
expect "alerts still come" "high|normal" alert
start clickhouse
expect "searches answer again" "detections" search

echo "Qdrant is away"
stop qdrant
expect "searches still answer" "detections" search
expect "alerts still come" "high|normal" alert
start qdrant

echo "PostgreSQL is away"
stop postgres
expect "the API says that a database is not available" "503" search
expect "reports are still stored" "^from" stream_grows
expect "a package for the vendor can still be made" "^support-" package
start postgres
expect "alerts come again" "high|normal" alert

echo "NATS is away"
stop nats
expect "searches still answer" "detections" search
start nats
expect "reports are stored again" "^from" stream_grows
expect "alerts come again" "high|normal" alert

echo "The recording server is away"
stop mediamtx
expect "alerts still come" "high|normal" alert
expect "the cameras show as not recorded" "offline" cameras
start mediamtx
expect "all four are recorded again" "^4 recorded" recorded

echo "The cameras are away"
stop demo-cameras
expect "they show as not recorded" "offline" cameras
expect "alerts still come" "high|normal" alert
start demo-cameras
expect "all four are recorded again" "^4 recorded" recorded

echo "The power fails"
cut_the_power
start_services
expect "reports are stored again" "^from" stream_grows
expect "alerts come again" "high|normal" alert
expect "all four cameras are recorded again" "^4 recorded" recorded

echo "The traffic stops"
stop camsim
expect "every detection arrived in ClickHouse and in Qdrant, and none became a dead letter" "^$baseline\$" balance
expect "the videos of the alerts are as they were stored" "as they were stored" videos
status
