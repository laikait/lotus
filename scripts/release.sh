#!/usr/bin/env bash
# Builds the Linux installers (.deb and .rpm, amd64 and arm64) into dist/, with SHA256SUMS.
#
#   scripts/release.sh [version]        (default: git describe)
#
# There are no compressed archives: every platform gets an installer. The other installers are built on their own
# systems (the release workflow runs each one):
#   Windows  scripts/build-installer.ps1   (Inno Setup)
#   macOS    scripts/build-macos-pkg.sh    (pkgbuild)
#   FreeBSD  scripts/build-freebsd-pkg.sh  (pkg)
# Needs nfpm (see scripts/build-packages.sh). dist/ is emptied first.
set -euo pipefail
cd "$(dirname "$0")/.."

VERSION="${1:-$(git describe --tags --always --dirty 2>/dev/null || echo 0.0.0-dev)}"
command -v "${NFPM:-nfpm}" >/dev/null 2>&1 || { echo "nfpm was not found: install it (see scripts/build-packages.sh) or set NFPM=/path/to/nfpm" >&2; exit 1; }

rm -rf dist
mkdir -p dist
bash scripts/build-packages.sh "$VERSION"
(cd dist && (sha256sum lotus[-_]* 2>/dev/null || shasum -a 256 lotus[-_]*) > SHA256SUMS)
echo; cat dist/SHA256SUMS
