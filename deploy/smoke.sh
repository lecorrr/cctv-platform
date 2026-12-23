#!/bin/sh
# Checks the running demo from the outside: an alert arrives, its vehicle is found although one character of the
# plate is wrong, a video shows the moment of its alert, the audit log is intact, the metrics are collected, and what
# goes to the vendor gives nobody away.
set -eu
cd "$(dirname "$0")/.."

compose() { docker compose --profile demo --progress quiet "$@"; }
opcli() { compose run --rm --no-TTY opcli "$@" < /dev/null; }

fail() {
    echo "$1" >&2
    exit 1
}

# The simulator meets a watched plate every few seconds.
plate=$(opcli alerts -count 1 -wait 2m | awk '{ print $4 }')
[ -n "$plate" ] || fail "no alert came"
echo "alert:  $plate"

wrong="${plate%?}7"
attempt=1
until found=$(opcli search -plate "$wrong" -match similar -reason "smoke test of the stack" | grep "$plate"); do
    [ "$attempt" -lt 10 ] || fail "a search for $wrong does not find $plate"
    attempt=$((attempt + 1))
    sleep 1 # a new detection takes a second to become searchable
done
echo "search: $wrong finds $(echo "$found" | head -n 1)"

# The simulator draws the time into its pictures, in binary along the lower edge. Here it is read back from the video.
video=$(mktemp)
unpacked=$(mktemp -d)
trap 'rm -rf "$video" "$unpacked"' EXIT
told=$(opcli video -wait 3m 2>&1 > "$video") || fail "no video came: $told"
from=$(echo "$told" | sed -n 's/^video from \([^ ]*\) to .*/\1/p')
to=$(echo "$told" | sed -n 's/^video from .* to \([^ ]*\)$/\1/p')
clocks() {
    compose exec --no-TTY demo-cameras ffmpeg -loglevel error -i - \
        -vf "crop=iw:8:0:ih-12,scale=40:1:flags=area,format=gray" -fps_mode vfr -f rawvideo - < "$video"
}
shown=$(clocks | compose run --rm --no-deps --no-TTY camsim camsim check-video -from "$from" -to "$to") ||
    fail "the video does not show what it should"
echo "video:  $(echo "$told" | grep 'first seen'), $shown"

intact=$(compose run --rm --no-TTY ctl videos verify < /dev/null) || fail "the videos are not as they were stored: $intact"
echo "        $intact"

intact=$(export LOGIN=iryna && opcli audit | grep "the chain is intact") || fail "the audit log is not intact"
echo "audit:  $intact"

prometheus() { compose exec --no-TTY prometheus "$@" < /dev/null; }
away=$(prometheus promtool query instant http://127.0.0.1:9090 'up == 0 or absent(up)')
[ -z "$away" ] || fail "Prometheus does not reach: $away"
broken=$(prometheus wget -q -O - http://127.0.0.1:9090/api/v1/rules | grep -o '"lastError":"[^"]*"' | head -n 1) || true
[ -z "$broken" ] || fail "a rule for an alarm does not work: $broken"
echo "alarms: $(prometheus promtool query instant http://127.0.0.1:9090 'count(up)' | awk '{ print $3 }') programs are watched"

package=$(HOURS=1 deploy/support.sh | sed -n 's/^saved \([^,]*\),.*/\1/p')
tar -xzf "$package" -C "$unpacked" --strip-components 1
rm "$package"
grep -q "in ClickHouse" "$unpacked/platform/status.txt" || fail "the package for the vendor does not say how the platform is doing"
given=$(grep -rnowE "[ABCEHIKMOPTX]{2}[0-9]{4}[ABCEHIKMOPTX]{2}|$wrong" "$unpacked" | head -n 3) || true
[ -z "$given" ] || fail "the package for the vendor has plates in it: $given"
echo "vendor: a package of $(find "$unpacked" -type f | wc -l) files without a plate in it"
