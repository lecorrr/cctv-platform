#!/bin/sh
# Registers the made-up site once and starts the simulator.
set -eu
cd "$(dirname "$0")/.."
if ! grep -q '^DEMO_DEVICE_KEY=' .env; then
    settings=$(docker compose run --rm --no-TTY ctl demo)
    case "$settings" in
        DEMO_DEVICE_KEY=*) printf '%s\n' "$settings" >> .env ;;
        *) echo "unexpected answer: $settings" >&2; exit 1 ;;
    esac
fi
docker compose --profile demo up --detach --wait camsim
cat <<'TEXT'

The simulator reports 20 vehicles a second from 12 cameras. Next:

  make alerts                          live alerts, as the supervisor olena
  LOGIN=andrii make alerts             the same as an operator who has the Bridge cameras only
  make search PLATE='*77*' MATCH=pattern
  LOGIN=iryna make audit               who searched for what, as the auditor
TEXT
