#!/usr/bin/env bash
# Packages one Go service from components/<name> as a pacman package.
#
# Usage: packages/go-service/build.sh <component> <pkgver> <output-dir>
#
# Run from the repository root, as root, in the Arch build container with go
# and base-devel installed (.github/workflows/build-packages.yaml).
#
# This file is the whole recipe. It is hashed into the package's name
# (scripts/package-set.py), so a change here rebuilds the three services
# instead of reusing packages made by the old recipe. Keep it that way: a
# build flag or PKGBUILD field set in workflow YAML would not be hashed.
#
# What must stay true (feral-file#3551; scripts/verify.sh pins both):
# - feral-controld provides feral-controld-control-v1 when it carries the
#   control protocol (control/). The updater on a device that holds
#   controller state reads that marker from the new image's pacman database
#   and refuses an image without it (ota-control-state.sh).
# - A feral-controld that dials the device-ID relay (relaywire/) without the
#   control authority (control/) would accept plaintext commands from anyone
#   who knows the device ID. It is refused here.
set -euo pipefail

COMP=${1:?component}
VER=${2:?pkgver}
OUT=${3:?output directory}

case "$COMP" in
  feral-controld) DESC='Feral File Controld Service' ;;
  feral-sys-monitord) DESC='Feral File System Monitord' ;;
  feral-watchdog) DESC='Feral File Watchdog' ;;
  *) echo "unknown Go service: $COMP" >&2; exit 2 ;;
esac

SRC="components/$COMP"
[ -f "$SRC/go.mod" ] || { echo "$SRC is not a Go module" >&2; exit 1; }

if [ "$COMP" = "feral-controld" ] && [ -d "$SRC/relaywire" ] && [ ! -d "$SRC/control" ]; then
  echo "::error::feral-controld has relaywire/ but no control/: refusing to build an unauthenticated v2 relay client (feral-file#3551)" >&2
  exit 1
fi
CONTROL_PROVIDES=""
if [ "$COMP" = "feral-controld" ] && [ -d "$SRC/control" ]; then
  CONTROL_PROVIDES="provides=('feral-controld-control-v1')"
fi

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
tar czf "$WORK/$COMP.tar.gz" -C "$SRC" .

cat > "$WORK/PKGBUILD" <<EOF
# Maintainer: Feral File
pkgname=${COMP}
pkgver=${VER}
pkgrel=1
pkgdesc="${DESC}"
arch=('x86_64' 'aarch64')
url="https://github.com/feral-file/ffos"
license=('MIT')
depends=()
makedepends=('go')
${CONTROL_PROVIDES}
options=(!strip)

source=("${COMP}.tar.gz")
sha256sums=('SKIP')

build() {
  cd "\$srcdir"
  go build -v -o "${COMP}"
}

package() {
  install -Dm755 "\$srcdir/${COMP}" "\$pkgdir/usr/bin/${COMP}"
}
EOF

# makepkg refuses to run as root.
id builder >/dev/null 2>&1 || useradd -m builder
chown -R builder:builder "$WORK"
(cd "$WORK" && su builder -c "makepkg -f --skipinteg")

mkdir -p "$OUT"
cp "$WORK"/*.pkg.tar.zst "$OUT/"
ls -la "$OUT"
