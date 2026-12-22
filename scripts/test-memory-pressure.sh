#!/bin/bash
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
# What the kernel kills first when memory runs out is decided by oom_score_adj
# values in files that nothing else compares.
system="$root/archiso-ff1/airootfs/etc/systemd"
user="$root/users/feralfile/systemd-services"
fail() { echo "test-memory-pressure: $*" >&2; exit 1; }
adj() {
  local value
  value=$(sed -n 's/^OOMScoreAdjust=//p' "$1")
  [[ $value =~ ^-?[0-9]+$ ]] || fail "$1 needs one OOMScoreAdjust="
  echo "$value"
}
artwork=$(sed -n 's/.*oom_score_adj") << \([0-9]*\);.*/\1/p' "$root/components/feral-display/src/player_main.cpp")
[[ $artwork == 1000 ]] || fail "feral-display must raise its artwork to 1000"
ipfs=$(adj "$user/feral-ipfs.service")
kiosk=$(adj "$user/chromium-kiosk.service")
# The host stays below everything Chromium lowers itself to (0-300, plus memory).
(( artwork > ipfs + 100 && ipfs > 300 && kiosk == 0 )) ||
  fail "order must be artwork > IPFS > playback host at 0, got $artwork $ipfs $kiosk"
for unit in NetworkManager wpa_supplicant tailscaled user@1000; do
  value=$(adj "$system/system/$unit.service.d/20-ff1-oom.conf")
  (( value <= -500 )) || fail "$unit must be protected, got $value"
done
# The daemons take their protection from user@1000.
for unit in feral-controld feral-watchdog feral-sys-monitord; do
  if grep -q '^OOMScoreAdjust=' "$user/$unit.service"; then fail "$unit must inherit OOMScoreAdjust"; fi
done
grep -q '^RuntimeWatchdogSec=[1-9]' "$system/system.conf.d/10-ff1-watchdog.conf" || fail "the hardware watchdog must be armed"
# Without these the kernel does not kill in time, or a lost session stays lost,
# and nothing else in the build would notice.
etc="$root/archiso-ff1/airootfs/etc"
grep -q '^ACTION=="add".*ATTR{\[module/ttm\]parameters/pages_limit}="[0-9]\{10,\}"$' "$etc/udev/rules.d/90-ff1-ttm-no-swapout.rules" || fail "TTM must not swap out"
if grep -rqs 'pages_limit' "$etc/modprobe.d"; then fail "pages_limit in modprobe.d also changes the GTT size, and the player finds no EGL config"; fi
grep -q '^w /sys/kernel/mm/lru_gen/min_ttl_ms - - - - [1-9]' "$etc/tmpfiles.d/ff1-memory.conf" || fail "the kernel must not thrash without end"
grep -q '^OOMPolicy=continue$' "$user/chromium-kiosk.service" || fail "the playback host must outlive its artwork"
grep -q '^Restart=on-failure$' "$system/system/user@1000.service.d/20-ff1-oom.conf" || fail "the user session must come back"
grep -q '^PartOf=user@1000.service$' "$system/system/feral-kiosk-startup.service" || fail "the session's services must come back"
grep -q '^FailureAction=reboot$' "$system/system/dbus-broker.service.d/20-ff1-reboot.conf" || fail "a lost system bus must reboot"
echo 'Memory pressure order passed'
