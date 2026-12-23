#!/bin/sh
# Starts a second installation on this machine and makes it the centre of the demo: it gets passwords and databases of
# its own, the demo joins it as the site Kyiv, and it looks for six plates there. It may run again at any time.
set -eu
cd "$(dirname "$0")/.."

site() { docker compose --progress quiet run --rm --no-TTY ctl "$@"; }
centre() { docker compose --env-file .env.centre --progress quiet "$@"; }
centrectl() { centre run --rm --no-TTY ctl "$@"; }

grep -q '^DEMO_DEVICE_KEY=' .env 2> /dev/null || {
    echo "Start the demo first: make demo" >&2
    exit 1
}
ENV_FILE=.env.centre PROJECT=cctv-centre deploy/secrets.sh
# The same ports as the first installation, on another address of this machine, and networks of its own.
sed -i 's/_BIND=127\.0\.0\.1$/_BIND=127.0.0.2/; s/^SUBNET=198\.18\.71$/SUBNET=198.18.72/' .env.centre
if ! grep -q '^COMPOSE_FILE=' .env.centre; then
    printf 'COMPOSE_PROJECT_NAME=cctv-centre\nCOMPOSE_FILE=compose.yaml:deploy/centre/compose.yaml\n' >> .env.centre
fi
sed -i '/^VERSION=/d' .env.centre
sed -n '/^VERSION=/p' .env >> .env.centre
centre up --detach --wait --remove-orphans api centre prometheus

centrectl centre show < /dev/null > /dev/null 2>&1 || centrectl centre make -address centre.demo:4443 < /dev/null
if ! site uplink show < /dev/null > /dev/null 2>&1; then
    # An answer that got lost leaves its site behind.
    centrectl site remove -name Kyiv < /dev/null > /dev/null 2>&1 || true
    request=$(site uplink request < /dev/null)
    answer=$(printf '%s\n' "$request" | centrectl site add -name Kyiv)
    printf '%s\n' "$answer" | site uplink join
fi
if ! grep -q '^DEMO_PASSWORD=' .env.centre; then
    settings=$(centrectl demo centre < /dev/null)
    case "$settings" in
        LOGIN=*) printf '%s\n' "$settings" >> .env.centre ;;
        *) echo "unexpected answer: $settings" >&2; exit 1 ;;
    esac
fi
cat <<'TEXT'

The demo is now the site Kyiv of a centre, which knows only what the site tells it. Next:

  make centre-alerts                   what the site reports about the plates of the centre, as halyna
  make centre-search PLATE='*77*' MATCH=pattern
  make centre-sites                    how the site is doing
  make centre-drill                    cut the line between the two and check what still works
  make centre-destroy                  delete the centre again; the site leaves it
TEXT
