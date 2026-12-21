#!/bin/sh
# Builds the macOS installer package dist/lotus-VERSION-ARCH.pkg. Run it on a Mac (it needs pkgbuild):
#   scripts/build-macos-pkg.sh [version]        (default: git describe)
# The package is NOT signed or notarized (that needs an Apple developer account): Gatekeeper warns when it is opened.
# Not tested: written without a Mac.
set -eu
cd "$(dirname "$0")/.."
VERSION="${1:-$(git describe --tags --always 2>/dev/null || echo 0.0.0)}"
VERSION="${VERSION#v}"
case "$VERSION" in [0-9]*) ;; *) VERSION="0.0.0.$VERSION" ;; esac
ARCH="$(uname -m | sed 's/x86_64/amd64/;s/arm64/arm64/')"
COMMIT="$(git rev-parse --short HEAD 2>/dev/null || echo unknown)"
LDFLAGS="-s -w -X github.com/laikait/lotus/pkg/version.Version=$VERSION -X github.com/laikait/lotus/pkg/version.Commit=$COMMIT"

root="$(mktemp -d)"
trap 'rm -rf "$root"' EXIT
mkdir -p "$root/usr/local/bin" "$root/Library/LaunchDaemons" "$root/usr/local/etc/lotus" "$root/usr/local/share/doc/lotus"
CGO_ENABLED=0 go build -trimpath -ldflags "$LDFLAGS" -o "$root/usr/local/bin/lotus" ./cmd/lotus
"$root/usr/local/bin/lotus" service unit --user _lotus --binary /usr/local/bin/lotus --config /usr/local/etc/lotus/main.conf > "$root/Library/LaunchDaemons/dev.lotus.server.plist"
sed 's|/etc/lotus/|/usr/local/etc/lotus/|g; s|/var/log/lotus/|/usr/local/var/log/lotus/|; s|/usr/share/doc/lotus|/usr/local/share/doc/lotus|g' packaging/main.conf > "$root/usr/local/etc/lotus/main.conf.sample"
cp LICENSE LICENSE-APACHE-2.0 THIRD_PARTY_NOTICES.md "$root/usr/local/share/doc/lotus/"
mkdir -p dist
pkgbuild --root "$root" --identifier dev.lotus.server --version "$VERSION" --scripts packaging/macos --install-location / "dist/lotus-$VERSION-$ARCH.pkg"
ls -l dist/lotus-*.pkg
echo "After installing:  sudo launchctl bootstrap system /Library/LaunchDaemons/dev.lotus.server.plist"
