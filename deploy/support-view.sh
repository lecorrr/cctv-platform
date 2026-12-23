#!/bin/sh
# Shows a support package at the vendor: what is missing in it, how things stood, and the dashboard of the site over
# the metrics that came along.
set -eu
cd "$(dirname "$0")/.."
package=${1:-}
if [ ! -f "$package" ]; then
    echo "Name the package: make support-view FILE=support-20261223-120000.tar.gz" >&2
    exit 1
fi
compose() { docker compose --file deploy/support-view/compose.yaml --progress quiet "$@"; }

compose down --volumes
# Prometheus reads the unpacked files as a user of its own.
umask 022
rm -rf .support
mkdir .support
tar -xzf "$package" -C .support --strip-components 1 --no-same-owner --no-same-permissions
{
    find .support/platform/metrics -name '*.txt' -exec cat {} +
    echo '# EOF'
} > .support/metrics.txt

for file in .support/platform/about.txt .support/platform/status.txt .support/problems.txt .support/platform/problems.txt; do
    [ ! -e "$file" ] || { cat "$file" && echo; }
done
# From the first to the last sample, in milliseconds.
span=$(awk '$NF + 0 > 0 { if (!from || $NF < from) from = $NF; if ($NF > to) to = $NF }
    END { printf "from=%d&to=%d", from * 1000, to * 1000 }' .support/metrics.txt)
echo "loading the metrics"
compose up --detach --wait grafana
cat <<TEXT

The dashboard, at the time of the package: http://127.0.0.1:8485/d/cctv-site?$span
The logs, the databases and the server are in the folder .support. Remove everything with: make support-close
TEXT
