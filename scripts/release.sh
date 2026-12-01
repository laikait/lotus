#!/usr/bin/env bash
# Builds the release archives into dist/ : one per platform, with the program, the
# licence, the README and the examples, and SHA256SUMS over all of them.
#
#   scripts/release.sh [version]        (default: git describe)
#
# The archives are reproducible enough to compare: -trimpath, no cgo, a fixed
# timestamp from the commit. Signing is a separate step (docs/packaging.md).
set -euo pipefail
cd "$(dirname "$0")/.."

VERSION="${1:-$(git describe --tags --always --dirty 2>/dev/null || echo 0.0.0-dev)}"
COMMIT="$(git rev-parse --short HEAD 2>/dev/null || echo unknown)"
EPOCH="$(git log -1 --format=%ct 2>/dev/null || date +%s)"
DATE="$(date -u -d "@$EPOCH" +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || date -u +%Y-%m-%dT%H:%M:%SZ)"
MODULE=github.com/laikait/lotus
LDFLAGS="-s -w -X $MODULE/pkg/version.Version=$VERSION -X $MODULE/pkg/version.Commit=$COMMIT -X $MODULE/pkg/version.Date=$DATE"
PLATFORMS="${PLATFORMS:-linux/amd64 linux/arm64 freebsd/amd64 windows/amd64 darwin/arm64}"
PLATFORMS="$(echo $PLATFORMS)" # one line, single spaces: the preflight and the build loop read the same list

# The archives for the Unix systems are made with python3 (it sets the file modes: the program must be executable,
# whatever file system this runs on); check it BEFORE dist/ is emptied.
need_python=
for p in $PLATFORMS; do
  [ "${p%/*}" = windows ] || need_python=yes
done
if [ -n "$need_python" ]; then
  python3 -c "import tarfile, gzip, io, zipfile" >/dev/null 2>&1 || { echo "python3 (with its tarfile, gzip and zipfile modules) is required to make the archives" >&2; exit 1; }
fi

rm -rf dist
mkdir -p dist
for p in $PLATFORMS; do
  os="${p%/*}"; arch="${p#*/}"
  name="lotus-${VERSION}-${os}-${arch}"
  stage="dist/$name"
  ext=""; [ "$os" = windows ] && ext=".exe"
  echo "building $name"
  mkdir -p "$stage"
  GOOS="$os" GOARCH="$arch" CGO_ENABLED=0 go build -trimpath -ldflags "$LDFLAGS" -o "$stage/lotus$ext" ./cmd/lotus
  cp LICENSE LICENSE-APACHE-2.0 THIRD_PARTY_NOTICES.md README.md SECURITY.md "$stage/"
  cp -r configs/examples "$stage/examples"
  if [ "$os" = windows ]; then
    (cd dist && python3 -c "
import zipfile,os,sys
n=sys.argv[1]
with zipfile.ZipFile(n+'.zip','w',zipfile.ZIP_DEFLATED) as z:
    for r,_,fs in os.walk(n):
        for f in sorted(fs):
            p=os.path.join(r,f); z.write(p,p)
" "$name" 2>/dev/null || zip -qr "$name.zip" "$name")
  else
    # The program must be executable (0755) and the rest plain files (0644) whatever the build machine's file system
    # says: on Windows a file has no execute bit, and the plain tar of such a file would give 0644.
    (cd dist && EPOCH="$EPOCH" python3 -c "
import tarfile,os,gzip,io,sys
n=sys.argv[1]
epoch=int(os.environ['EPOCH'])
def meta(ti):
    ti.uid=ti.gid=0; ti.uname=ti.gname=''; ti.mtime=epoch
    ti.mode=0o755 if (ti.isdir() or ti.name==n+'/lotus') else 0o644
    return ti
names=[n]
for r,ds,fs in os.walk(n):
    ds.sort()
    names+=[os.path.join(r,d) for d in ds]+[os.path.join(r,f) for f in sorted(fs)]
raw=io.BytesIO()
with tarfile.open(fileobj=raw,mode='w',format=tarfile.GNU_FORMAT) as t:
    for p in sorted(set(names)):
        t.add(p,arcname=p.replace(os.sep,'/'),recursive=False,filter=meta)
with open(n+'.tar.gz','wb') as f:
    with gzip.GzipFile(fileobj=f,mode='wb',mtime=epoch) as g:
        g.write(raw.getvalue())
" "$name") || { echo "python3 is required to make the archives (the program must be marked executable in them)" >&2; exit 1; }
  fi
  rm -rf "$stage"
done
# .deb and .rpm packages for Linux (needs nfpm; skipped with a note when it is missing, PACKAGES=0 turns it off).
if [ "${PACKAGES:-1}" != 0 ]; then
  if command -v "${NFPM:-nfpm}" >/dev/null 2>&1; then
    bash scripts/build-packages.sh "$VERSION"
  else
    echo "note: nfpm was not found, so no .deb/.rpm packages were built (scripts/build-packages.sh)" >&2
  fi
fi
(cd dist && (sha256sum lotus[-_]* 2>/dev/null || shasum -a 256 lotus[-_]*) > SHA256SUMS)
echo; cat dist/SHA256SUMS
