#!/bin/bash
# Checks a built ISO from the inside: the packaged root must hold exactly the
# package set this build selected and a display runtime that can start.
#
# Usage: verify-native-iso.sh <iso> <manifest.json>
#
# The manifest is the one scripts/package-set.py wrote for this build. Package
# versions are derived from input hashes, so "the image holds the manifest's
# versions" is how a build proves it installed the packages it selected and
# not something a mirror or a cache offered under the same name.
set -euo pipefail
iso=$1
manifest=$2
display=feral-display
# Check the packaged filesystem from the ISO itself.
xorriso -osirrox on -indev "$iso" -extract /arch/x86_64/airootfs.sfs /build/root.sfs
unsquashfs -d /build/native-check /build/root.sfs etc/pacman.conf var/lib/pacman/local home/feralfile/scripts/start-kiosk.sh home/feralfile/systemd-services "usr/bin/$display" "usr/lib/$display" "usr/share/$display/ffos-worker-packages.lock"
root=/build/native-check
# The image knows the Arch repositories and nothing else: no package
# repository of ours, and not the build's file:// repository.
! grep -Eq 'native-build|native/os|TrustAll' "$root/etc/pacman.conf" || {
  echo "the image's pacman.conf names a build-only or retired package repository" >&2
  exit 1
}
runtime="$root/usr/lib/$display"
test -x "$runtime/$display"
test "$(stat -c %a "$runtime/chrome-sandbox")" = 4755
for retired in ff-egress ff-media-worker ff-cef-views-engine ff-cage-client ff-browser-launch ff-media-launch ff-player-import ff-player-cef-rollback; do
  test -z "$(find "$runtime" -name "$retired" -print -quit)"
done
while read -r package version; do
  test -d "$root/var/lib/pacman/local/$package-$version"
done < "$root/usr/share/$display/ffos-worker-packages.lock"
count=0
while read -r package version; do
  test -d "$root/var/lib/pacman/local/$package-$version" || {
    echo "the image does not hold $package $version from this build's package set" >&2
    exit 1
  }
  count=$((count + 1))
done < <(jq -r '.packages | to_entries[] | "\(.key) \(.value.version)"' "$manifest")
# A manifest jq could not read would leave the loop with nothing to check.
test "$count" -eq 5
# feral-file#3551: a device that holds controller state refuses an image
# whose feral-controld lacks this marker.
grep -qx 'feral-controld-control-v1' "$root/var/lib/pacman/local/feral-controld-$(jq -r '.packages["feral-controld"].version' "$manifest")/desc"
test -L "$root/usr/bin/$display"
test -f "$runtime/media/libff_decode.so"
! compgen -G "$root/var/lib/pacman/local/ff-player-native-*" || exit 1
! compgen -G "$root/var/lib/pacman/local/feral-player-*" || exit 1
! compgen -G "$root/var/lib/pacman/local/ff-player-[0-9]*" || exit 1
test ! -e "$root/home/feralfile/systemd-services/feral-player.service"
grep -Fq "/usr/lib/$display/$display" "$root/home/feralfile/scripts/start-kiosk.sh"
