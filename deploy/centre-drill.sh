#!/bin/sh
# Cuts the line between the demo and its centre, takes each of the two away, and checks that the site works on alone and
# that the centre gets everything afterwards.
set -eu
cd "$(dirname "$0")/.."

site() { docker compose --profile demo --progress quiet "$@"; }
centre() { docker compose --env-file .env.centre --progress quiet "$@"; }
sitectl() { site run --rm --no-TTY ctl "$@" < /dev/null 2>&1; }

[ -e .env.centre ] || {
    echo "Start the centre first: make centre" >&2
    exit 1
}

uplink() { sitectl uplink show; }
at_site() { site run --rm --no-TTY opcli alerts -count 1 -wait 20s < /dev/null 2>&1; }
at_centre() { centre run --rm --no-TTY opcli alerts -count 1 -wait 20s < /dev/null 2>&1; }
search() { centre run --rm --no-TTY opcli search -sites -reason "drill: what has the site seen" < /dev/null 2>&1; }

# How many alerts on plates of the centre the site has, and how many of them have arrived. The states count too.
query() {
    "$1" exec --no-TTY postgres psql --username cctv_owner --dbname cctv --tuples-only --no-align --command "$2" < /dev/null
}
compare() {
    here=$(query site "SELECT count(*), coalesce(sum(version), 0) FROM alerts WHERE centre_version IS NOT NULL")
    there=$(query centre "SELECT count(*), coalesce(sum(version), 0) FROM site_alerts a JOIN sites s ON s.id = a.site_id WHERE s.removed_at IS NULL")
    [ "$here" = "$there" ] && echo "equal: ${here%|*} alerts"
}
watched() { query site "SELECT string_agg(plate, ' ') FROM watch_entries WHERE centre_user IS NOT NULL AND removed_at IS NULL"; }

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

line=cctv-platform_outside
connect() {
    container=$(site ps --quiet uplink)
    docker network inspect --format '{{range $id, $c := .Containers}}{{$id}} {{end}}' "$line" | grep -q "$container" ||
        docker network connect "$line" "$container"
}
# Also after a failed check, nothing stays cut or switched off.
trap 'connect; site up --detach --wait; centre up --detach --wait api centre' EXIT
trap 'exit 130' INT TERM

echo "This takes about three minutes."
echo "The line is whole"
expect "the site is in touch with its centre" "state: +in touch" uplink
expect "alerts arrive at the centre" "Kyiv" at_centre
expect "the centre can search the site" "^Kyiv: [0-9]+ detections" search

echo "The line is cut"
docker network disconnect "$line" "$(site ps --quiet uplink)"
expect "the site notices" "NOT in touch" uplink
expect "alerts still come at the site" "high|normal" at_site
expect "the centre says that it knows nothing of the site" "Kyiv: SILENT" search
plate="KA$(date +%H%M)TT"
centre run --rm --no-TTY opcli watch -plate "$plate" -shared -reason "drill: added while the line is cut" < /dev/null
sleep 10 # so that something is missing at the centre
connect
expect "the site is in touch again" "state: +in touch" uplink
expect "it now looks for the plate that was added meanwhile" "$plate" watched
expect "alerts arrive at the centre again" "Kyiv" at_centre

echo "The centre is away"
centre stop centre postgres nats
expect "the site notices" "NOT in touch" uplink
expect "alerts still come at the site" "high|normal" at_site
centre up --detach --wait api centre
expect "alerts arrive at the centre again" "Kyiv" at_centre

echo "The power fails at the site"
site kill
site up --detach --wait
expect "the site is in touch again" "state: +in touch" uplink
expect "alerts arrive at the centre again" "Kyiv" at_centre

echo "The traffic stops"
site stop camsim
expect "every alert and every change of one has arrived at the centre" "^equal: [1-9]" compare
compare
