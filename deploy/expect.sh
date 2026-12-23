# shellcheck shell=sh
# For the drills.

# expect WHAT PATTERN COMMAND tries for a minute until the output of the command contains the pattern. At a site somebody
# waits for these answers, so one that takes longer is wrong, whatever it says.
expect() {
    printf '  %s ... ' "$1"
    began=$(date +%s)
    while :; do
        output=$("$3") || true
        took=$(($(date +%s) - began))
        if [ "$took" -gt "${PATIENCE:-60}" ]; then
            echo "FAILED after $took seconds"
            printf '%s\n' "$output" | grep . | tail -n 3
            exit 1
        fi
        if printf '%s' "$output" | grep -Eq "$2"; then
            echo "ok"
            return
        fi
        sleep 2
    done
}
