#!/usr/bin/env bash
# Pins which input nodes the image opens to artworks (ff1-is-gamepad, called by
# 71-ff1-gamepad.rules). The device names mark real capability words;
# the "pad with" cases are made up.
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
check="$root/archiso-ff1/airootfs/usr/local/bin/ff1-is-gamepad"
node=$(mktemp -d)
trap 'rm -r "$node"' EXIT
mkdir -p "$node/device/capabilities"

expect() { # yes|no, name, capabilities/key
  printf '%s\n' "$3" >"$node/device/capabilities/key"
  local got=no
  if bash "$check" "$node"; then got=yes; fi
  [[ "$got" == "$1" ]] || {
    printf 'ff1-is-gamepad: %s: got %s, want %s\n' "$2" "$got" "$1" >&2
    exit 1
  }
}

expect yes 'Xbox 360 pad (xpad)' '7cdb000000000000 0 0 0 0'
expect yes 'pad with media keys above the button range' '40000000 0 7fff000000000000 100000000 0 0 0'
expect yes 'flight stick (BTN_TRIGGER)' 'fff00000000 0 0 0 0'
# udev calls this one a joystick: a keyboard's System Control interface.
expect no 'SKN QingLong 4.0 System Control' 'c000 0 0 40000001000000 1200000000 0 100000800000000 40000010cc00 10168000000000 0'
expect no 'SKN QingLong 4.0 Keyboard' '1000000000007 ff98007a000007ff febeffdfffefffff fffffffffffffffe'
expect no 'mouse' 'ff0000 0 0 0 0'
expect no 'pad that can also type' '7cdb000000000000 0 0 0 fffffffffffffffe'
expect no 'pad with a keypad key' '1000000000000 0 0 8000 0'
expect no 'pad with an arrow key' '1000000000000 0 0 8000000000 0'
expect no 'pad with a mouse button' '1000000010000 0 0 0 0'
expect yes 'pad with volume keys' '1000000000000 0 0 c000000000000 0'
expect no 'power button' '10000000000000 0'
if bash "$check" "$node/missing"; then
  echo 'ff1-is-gamepad accepted a node without capabilities' >&2
  exit 1
fi
echo 'test-ff1-is-gamepad: OK'
