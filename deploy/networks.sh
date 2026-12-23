#!/bin/sh
# Fails when a network of the platform has other addresses than .env says: it was made before version 0.6.1, when Docker
# chose them, or somebody has changed SUBNET. A network keeps its addresses for as long as it exists, and it exists for
# as long as one container uses it.
set -eu
cd "$(dirname "$0")/.."
subnet=$(sed -n 's/^SUBNET=//p' .env)
for name in backend edge cameras outside; do
    addresses=$(docker network inspect --format '{{ range .IPAM.Config }}{{ .Subnet }}{{ end }}' "cctv-platform_$name" 2> /dev/null) || continue
    case "$addresses" in
        "$subnet".*) ;;
        *) echo "The network $name has the addresses $addresses, and not those of SUBNET in .env." >&2; exit 1 ;;
    esac
done
