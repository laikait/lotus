#!/bin/sh
# Builds the FreeBSD package dist/lotus-VERSION.pkg. Run it on FreeBSD (it needs pkg(8)):
#   scripts/build-freebsd-pkg.sh [version]        (default: git describe)
# Not tested: written without a FreeBSD machine.
set -eu
cd "$(dirname "$0")/.."
VERSION="${1:-$(git describe --tags --always 2>/dev/null || echo 0.0.0)}"
VERSION="${VERSION#v}"
case "$VERSION" in [0-9]*) ;; *) VERSION="0.0.0.$VERSION" ;; esac
ABI="$(uname -r | cut -d. -f1):$(uname -m | sed 's/amd64/amd64/;s/aarch64/aarch64/')"
COMMIT="$(git rev-parse --short HEAD 2>/dev/null || echo unknown)"
LDFLAGS="-s -w -X github.com/laikait/lotus/pkg/version.Version=$VERSION -X github.com/laikait/lotus/pkg/version.Commit=$COMMIT"

stage="$(mktemp -d)"; meta="$(mktemp -d)"
trap 'rm -rf "$stage" "$meta"' EXIT
mkdir -p "$stage/usr/local/bin" "$stage/usr/local/etc/rc.d" "$stage/usr/local/etc/lotus/sites.d" "$stage/var/log/lotus" "$stage/usr/local/share/doc/lotus"
CGO_ENABLED=0 go build -trimpath -ldflags "$LDFLAGS" -o "$stage/usr/local/bin/lotus" ./cmd/lotus
"$stage/usr/local/bin/lotus" service unit --user lotus --binary /usr/local/bin/lotus --config /usr/local/etc/lotus/main.conf > "$stage/usr/local/etc/rc.d/lotus"
chmod 0755 "$stage/usr/local/etc/rc.d/lotus"
sed 's|/etc/lotus/|/usr/local/etc/lotus/|g; s|/usr/share/doc/lotus|/usr/local/share/doc/lotus|g' packaging/main.conf > "$stage/usr/local/etc/lotus/main.conf.sample"
cp LICENSE LICENSE-APACHE-2.0 THIRD_PARTY_NOTICES.md "$stage/usr/local/share/doc/lotus/"
sed "s/@VERSION@/$VERSION/; s/@ABI@/$ABI/" packaging/freebsd/MANIFEST.in > "$meta/+MANIFEST"
cp packaging/freebsd/pre-install.sh "$meta/+PRE_INSTALL"
cp packaging/freebsd/post-install.sh "$meta/+POST_INSTALL"
mkdir -p dist
pkg create -m "$meta" -r "$stage" -p packaging/freebsd/pkg-plist -o dist/
ls -l dist/lotus-*.pkg
