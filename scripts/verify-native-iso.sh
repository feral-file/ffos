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
# One anchored grep on the file: the stock file mentions TrustAll in a
# commented example, and a pipe into grep -q could pass a bad file under
# pipefail.
! grep -Eq '^[[:space:]]*(\[native-build\]|Server[[:space:]]*=.*(native/os|native-repo)|SigLevel.*TrustAll)' "$root/etc/pacman.conf" || {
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
# feral-controld reads IPFS works through this node and has no other source for
# them, so an image that starts it must carry it.
if test -e "$root/home/feralfile/systemd-services/feral-ipfs.service"; then
  compgen -G "$root/var/lib/pacman/local/kubo-*" >/dev/null || { echo "feral-ipfs.service ships without kubo" >&2; exit 1; }
fi

# Content the image leaves out (archiso-ff1/pacman.conf NoExtract and the
# feral-display recipe). Read from the squashfs listing, not an extracted
# copy: symlink targets are absolute and would resolve against this
# container. Each line is "path" or "path<TAB>link target".
listing=/build/root.list
unsquashfs -ll /build/root.sfs | awk '
  $6 ~ /^squashfs-root/ { p = $6; sub(/^squashfs-root/, "", p)
    if ($7 == "->") print p "\t" $8; else print p }' > "$listing"
grep -qx '/usr/bin/pacman' "$listing" || { echo "could not read the image file listing" >&2; exit 1; }
# sed, not head, trims the report: head closes the pipe early, and under
# pipefail that would make a failing check read as a passing one.
left_out='^/usr/share/(man|info|gtk-doc)/.'
[ "${DEV_ISO:-false}" = true ] || left_out="$left_out|^/usr/share/gir-1[.]0/.|^/usr/include/.|^/usr/lib/([^/]+/)*lib[^/]*[.]a\$"
if cut -f1 "$listing" | grep -E "$left_out" | sed -n 1,20p | grep .; then
  echo "the image holds files that archiso-ff1/pacman.conf says are not installed (first 20 above)" >&2
  exit 1
fi
if cut -f1 "$listing" | grep -E '^/usr/share/locale/.' | grep -Ev '^/usr/share/locale/(en[^/]*(/|$)|locale\.alias$)' | sed -n 1,20p | grep .; then
  echo "the image holds translations other than English (first 20 above)" >&2
  exit 1
fi
# X11 locale data is not a translation and must survive the rules above.
grep -q '^/usr/share/X11/locale/' "$listing"
# A licence must not be left as a dangling link into a directory that was
# not installed.
awk -F'\t' 'NR == FNR { have[$1]; next }
  $1 ~ /^\/usr\/share\/licenses\// && NF == 2 {
    target = $2
    if (target !~ /^\//) { dir = $1; sub(/\/[^\/]*$/, "", dir); target = dir "/" target }
    if (target ~ /\/\.\.?(\/|$)/) next
    if (!(target in have)) { print $1 " -> " $2; bad = 1 }
  }
  END { exit bad }' <(cut -f1 "$listing") "$listing" || {
  echo "the licence links above point at files the image does not hold" >&2
  exit 1
}
grep -qx "/usr/lib/$display/locales/en-US.pak" "$listing"
if cut -f1 "$listing" | grep -E "^/usr/lib/$display/locales/." | grep -Ev '/en-US[^/]*$' | grep .; then
  echo "the image holds CEF locale packs other than en-US" >&2
  exit 1
fi
test -f "$runtime/media/libff_decode.so"
! compgen -G "$root/var/lib/pacman/local/ff-player-native-*" || exit 1
! compgen -G "$root/var/lib/pacman/local/feral-player-*" || exit 1
! compgen -G "$root/var/lib/pacman/local/ff-player-[0-9]*" || exit 1
test ! -e "$root/home/feralfile/systemd-services/feral-player.service"
grep -Fq "/usr/lib/$display/$display" "$root/home/feralfile/scripts/start-kiosk.sh"
