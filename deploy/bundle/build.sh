#!/bin/sh
# Builds the one file that a server without internet is installed from: every image, k3s, Helm, the chart and the
# scripts, with a checksum of each and a signature of the vendor over the checksums. "make bundle" starts it, after it
# has built the image of the platform. The downloads stay in dist/downloads for the next time.
set -eu
cd "$(dirname "$0")/../.."
version=${1:?which version}
k3s=v1.37.4+k3s1
k3s_installer=ed01f89fd977bf20ac1516bbebf8370bf3ddbaa55dac8aba610956a4c78cc00b
helm=v4.3.3
downloads=dist/downloads
bundle=dist/cctv-platform-$version

fetch() { # URL FILE
    [ -e "$downloads/$2" ] && return
    echo "downloading $2"
    curl --fail --silent --show-error --location --proto '=https' --output "$downloads/$2.partial" "$1"
    mv "$downloads/$2.partial" "$downloads/$2"
}
check() { # SHA256 FILE
    echo "$1  $downloads/$2" | sha256sum --check --quiet || { rm "$downloads/$2"; exit 1; }
}

mkdir -p "$downloads"
rm -rf "$bundle"
mkdir -p "$bundle/bin" "$bundle/k3s" "$bundle/images" "$bundle/deploy/platform"

release=https://github.com/k3s-io/k3s/releases/download/$(echo $k3s | sed 's/+/%2B/')
fetch "$release/sha256sum-amd64.txt" "k3s-$k3s.sha256"
for file in k3s k3s-airgap-images-amd64.tar.zst; do
    fetch "$release/$file" "$k3s-$file"
    check "$(awk -v f="$file" '$2 == f { print $1 }' "$downloads/k3s-$k3s.sha256")" "$k3s-$file"
done
fetch "https://raw.githubusercontent.com/k3s-io/k3s/$k3s/install.sh" "$k3s-install.sh"
check "$k3s_installer" "$k3s-install.sh"
fetch "https://get.helm.sh/helm-$helm-linux-amd64.tar.gz" "helm-$helm.tar.gz"
fetch "https://get.helm.sh/helm-$helm-linux-amd64.tar.gz.sha256" "helm-$helm.sha256"
check "$(cat "$downloads/helm-$helm.sha256")" "helm-$helm.tar.gz"

cp "$downloads/$k3s-k3s" "$bundle/k3s/k3s"
cp "$downloads/$k3s-install.sh" "$bundle/k3s/install.sh"
cp "$downloads/$k3s-k3s-airgap-images-amd64.tar.zst" "$bundle/images/k3s.tar.zst"
echo "$k3s" > "$bundle/k3s/version"
tar -xzf "$downloads/helm-$helm.tar.gz" -C "$bundle/bin" --strip-components 1 linux-amd64/helm
chmod +x "$bundle/k3s/k3s" "$bundle/k3s/install.sh"

# The images that the chart names, and no other list of them. The demo is part of it: "cctv demo" shows on a new server
# that everything works.
helm_here=$bundle/bin/helm
images=$("$helm_here" template cctv deploy/chart --set version="$version" --set demo.enabled=true 2> /dev/null | sed -n 's/^ *image: //p' | sort -u)
for image in $images; do
    case "$image" in
        cctv-platform:*) ;;
        *) docker image inspect "$image" > /dev/null 2>&1 || docker pull --quiet --platform linux/amd64 "$image" ;;
    esac
done
echo "packing the images"
# shellcheck disable=SC2086 # one word for each image
docker save $images | zstd --quiet --threads=0 -o "$bundle/images/platform.tar.zst"

"$helm_here" package deploy/chart --version "${version#v}" --app-version "$version" --destination "$bundle" > /dev/null 2>&1
mv "$bundle"/cctv-platform-*.tgz "$bundle/chart.tgz"
cp deploy/platform.sh deploy/backup.sh deploy/restore.sh deploy/support.sh deploy/demo.sh deploy/secrets.sh "$bundle/deploy/"
cp deploy/platform/kubernetes.sh "$bundle/deploy/platform/"
cp deploy/bundle/install.sh deploy/bundle/cctv deploy/bundle/README.txt docs/operating.md .env.example "$bundle/"
echo "$version" > "$bundle/version"

(cd "$bundle" && find . -type f ! -name 'SHA256SUMS*' -print0 | sort -z | xargs -0 sha256sum > SHA256SUMS)
if [ ! -e .vendor/release.key ]; then
    mkdir -p -m 700 .vendor
    (umask 077 && openssl genpkey -algorithm ed25519 -out .vendor/release.key)
fi
openssl pkey -in .vendor/release.key -pubout -out "$bundle/vendor.pub"
openssl pkeyutl -sign -rawin -inkey .vendor/release.key -in "$bundle/SHA256SUMS" -out "$bundle/SHA256SUMS.sig"
tar -cf "$bundle-amd64.tar" -C dist "cctv-platform-$version"
rm -rf "$bundle"
echo "built $bundle-amd64.tar, $(du -h "$bundle-amd64.tar" | cut -f 1)"
echo "Its signature is of the key $(openssl pkey -in .vendor/release.key -pubout -outform DER | sha256sum | cut -c 1-32)"
