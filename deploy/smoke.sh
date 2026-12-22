#!/bin/sh
# Checks the running demo from the outside: an alert arrives, its vehicle is found although one character of the
# plate is wrong, and the audit log is intact.
set -eu
cd "$(dirname "$0")/.."

opcli() { docker compose --progress quiet run --rm --no-TTY opcli "$@"; }

fail() {
    echo "$1" >&2
    exit 1
}

# The simulator meets a watched plate every few seconds.
plate=$(timeout 120 docker compose --progress quiet run --rm --no-TTY opcli alerts -count 1 | awk '{ print $4 }')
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

intact=$(export LOGIN=iryna && opcli audit | grep "the chain is intact") || fail "the audit log is not intact"
echo "audit:  $intact"
