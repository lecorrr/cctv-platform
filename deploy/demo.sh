#!/bin/sh
# Registers the made-up site once, starts the simulator and connects its cameras.
set -eu
cd "$(dirname "$0")/.."
if ! grep -q '^DEMO_DEVICE_KEY=' .env; then
    settings=$(docker compose run --rm --no-TTY ctl demo)
    case "$settings" in
        DEMO_DEVICE_KEY=*) printf '%s\n' "$settings" >> .env ;;
        *) echo "unexpected answer: $settings" >&2; exit 1 ;;
    esac
fi
docker compose --profile demo up --detach --wait camsim demo-cameras
docker compose --progress quiet run --rm --no-TTY ctl demo video < /dev/null
cat <<'TEXT'

The simulator reports 20 vehicles a second from 12 cameras, and four of them have video. Next:

  make alerts                          live alerts, as the supervisor olena
  LOGIN=andrii make alerts             the same as an operator who has the Bridge cameras only
  make video                           the video of the newest alert, saved to alert.mp4
  make cameras                         the cameras, and since when they are recorded
  make licence                         a licence as a customer gets it, signed and installed
  make search PLATE='*77*' MATCH=pattern
  LOGIN=iryna make audit               who searched for what, as the auditor
  make centre                          a second installation as the centre of this one
TEXT
