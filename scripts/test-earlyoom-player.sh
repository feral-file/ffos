#!/bin/bash
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
test_root=$(mktemp -d)
trap 'rm -rf "$test_root"' EXIT
# Redirect only the fixed state directory in a private test copy. Never write
# the machine's actual OOM counters while exercising the production hook.
sed "s|STATE_DIR=\"/var/lib/oom_state\"|STATE_DIR=\"$test_root/state\"|" \
  "$root/archiso-ff1/airootfs/root/scripts/earlyoom-hook.sh" > "$test_root/hook.sh"
grep -Fq "STATE_DIR=\"$test_root/state\"" "$test_root/hook.sh"
mkdir -p "$test_root/bin" "$test_root/state"
printf '#!/bin/sh\nexit 0\n' > "$test_root/bin/logger"
chmod +x "$test_root/bin/logger"
export PATH="$test_root/bin:$PATH"
count=0
for name in chrome chromium ff-media-worker ff-player-nativ feral-display cage; do
  echo 0 > "$test_root/state/chromium-oom-kill-last-event"
  EARLYOOM_NAME="$name" EARLYOOM_CMDLINE="/$name" bash "$test_root/hook.sh"
  count=$((count+1))
  test "$(cat "$test_root/state/chromium-oom-kill-count")" = "$count"
done
EARLYOOM_NAME=unrelated EARLYOOM_CMDLINE=/usr/bin/unrelated bash "$test_root/hook.sh"
test "$(cat "$test_root/state/chromium-oom-kill-count")" = "$count"
EARLYOOM_NAME=chrome EARLYOOM_CMDLINE=/engine/chrome bash "$test_root/hook.sh"
test "$(cat "$test_root/state/chromium-oom-kill-count")" = "$count"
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
for name in feral-display ff-media-worker chromium; do expect "$name" 1 0; done
for name in feral-controld feral-watchdog feral-sys-monit systemd systemd-journal; do expect "$name" 0 1; done
for name in NetworkManager tailscaled vmagent cage feral-displayx; do expect "$name" 0 0; done
echo 'Native player/engine OOM accounting, dedup and recovery preference passed'
