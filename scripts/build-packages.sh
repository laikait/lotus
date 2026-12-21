#!/usr/bin/env bash
# Builds the .deb and .rpm packages (linux amd64 and arm64) into dist/ with nfpm.
#
#   scripts/build-packages.sh [version]        (default: git describe)
#
# Needs nfpm (https://nfpm.goreleaser.com; the release workflow installs a pinned version):
#   go install github.com/goreleaser/nfpm/v2/cmd/nfpm@v2.49.0
# Set NFPM=/path/to/nfpm when it is not on PATH. Does not delete dist/ (scripts/release.sh calls this).
set -euo pipefail
cd "$(dirname "$0")/.."

NFPM="${NFPM:-nfpm}"
command -v "$NFPM" >/dev/null 2>&1 || { echo "nfpm was not found (see the top of this script)" >&2; exit 1; }

VERSION="${1:-$(git describe --tags --always --dirty 2>/dev/null || echo 0.0.0-dev)}"
VERSION="${VERSION#v}"
# Packages want a version that starts with a digit.
case "$VERSION" in [0-9]*) ;; *) VERSION="0.0.0-$VERSION" ;; esac
COMMIT="$(git rev-parse --short HEAD 2>/dev/null || echo unknown)"
EPOCH="$(git log -1 --format=%ct 2>/dev/null || date +%s)"
DATE="$(date -u -d "@$EPOCH" +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || date -u +%Y-%m-%dT%H:%M:%SZ)"
LDFLAGS="-s -w -X github.com/laikait/lotus/pkg/version.Version=$VERSION -X github.com/laikait/lotus/pkg/version.Commit=$COMMIT -X github.com/laikait/lotus/pkg/version.Date=$DATE"

mkdir -p dist
for arch in ${ARCHES:-amd64 arm64}; do
  stage="dist/pkg"
  rm -rf "$stage" && mkdir -p "$stage"
  echo "building the linux/$arch program"
  GOOS=linux GOARCH="$arch" CGO_ENABLED=0 go build -trimpath -ldflags "$LDFLAGS" -o "$stage/lotus" ./cmd/lotus
  cp -r configs/examples "$stage/examples"
  find "$stage/examples" -type d -exec chmod 0755 {} +
  find "$stage/examples" -type f -exec chmod 0644 {} +
  for fmt in deb rpm; do
    echo "packaging $fmt $arch"
    SOURCE_DATE_EPOCH="$EPOCH" VERSION="$VERSION" ARCH="$arch" \
      "$NFPM" package --config packaging/nfpm.yaml --packager "$fmt" --target dist/
  done
  rm -rf "$stage"
done
ls -l dist/*.deb dist/*.rpm
