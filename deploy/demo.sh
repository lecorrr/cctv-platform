#!/bin/sh
# Registers the made-up site once, starts the simulator and connects its cameras.
set -eu
cd "$(dirname "$0")/.."
. deploy/platform.sh
if ! grep -q '^DEMO_DEVICE_KEY=' "$settings"; then
    made=$(run ctl demo < /dev/null)
    case "$made" in
        DEMO_DEVICE_KEY=*) printf '%s\n' "$made" >> "$settings" ;;
        *) fail "unexpected answer: $made" ;;
    esac
fi
start_demo
run ctl demo video < /dev/null
echo
echo "The simulator reports 20 vehicles a second from 12 cameras, and four of them have video."
[ "$platform" = compose ] || exit 0
cat <<'TEXT'
Next:

  make page                            where the page for operators is, and its password
  make alerts                          live alerts in the terminal, as the supervisor olena
  LOGIN=andrii make alerts             the same as an operator who has the Bridge cameras only
  make video                           the video of the newest alert, saved to alert.mp4
  make cameras                         the cameras, and since when they are recorded
  make licence                         a licence as a customer gets it, signed and installed
  make search PLATE='*77*' MATCH=pattern
  LOGIN=iryna make audit               who searched for what, as the auditor
  make centre                          a second installation as the centre of this one
TEXT
