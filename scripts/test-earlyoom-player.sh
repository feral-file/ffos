#!/bin/bash
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
# Apply the shipped regexes to real FF1 process names (comm, 15 chars max), so a
# rename or a broad prefix cannot silently shield the player again.
conf="$root/archiso-ff1/airootfs/etc/systemd/system/earlyoom.service.d/override.conf"
prefer=$(sed -n "s/.*--prefer '\([^']*\)'.*/\1/p" "$conf")
avoid=$(sed -n "s/.*--avoid '\([^']*\)'.*/\1/p" "$conf")
test -n "$prefer" && test -n "$avoid"
# Each name must land in exactly the expected class: 1 = matches.
expect() {
  local name=$1 want_prefer=$2 want_avoid=$3 got_prefer=0 got_avoid=0
  if grep -Eq "$prefer" <<<"$name"; then got_prefer=1; fi
  if grep -Eq "$avoid" <<<"$name"; then got_avoid=1; fi
  if [[ $got_prefer != "$want_prefer" || $got_avoid != "$want_avoid" ]]; then
    echo "earlyoom class for $name: prefer=$got_prefer avoid=$got_avoid" >&2
    exit 1
  fi
}
for name in feral-display ff-media-worker; do expect "$name" 1 0; done
for name in feral-controld feral-watchdog feral-sys-monit systemd systemd-journal; do expect "$name" 0 1; done
for name in NetworkManager tailscaled vmagent cage feral-displayx; do expect "$name" 0 0; done
echo 'Native player earlyoom preference passed'
