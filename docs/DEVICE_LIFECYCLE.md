# FF1 Device Lifecycle and Recovery

For provisioning, captive portal, setup narration states, and claim/command flows, see [`docs/api-design.md`](api-design.md) and `components/feral-controld/provisioning/session.go`. For btrfs OTA snapshot rotation and rollback mechanics, see [`docs/SNAPSHOT_SYSTEM_V2_FLOW.md`](SNAPSHOT_SYSTEM_V2_FLOW.md).

## Update rollback posture

There is **no last-version rollback**: OTA promotion deletes the previous root subvolume in early boot before any userspace health signal exists (issue #122, accepted trade-off). Recovery from a bad-but-bootable version is a factory reset — via the `factoryReset` command when `feral-controld` is reachable, or via the keyboard-free power-cycle gesture below when it is not.

## Power-cycle factory reset (keyboard-free recovery)

The device ships without a keyboard and the boot menu is hidden (`timeout 0`, `editor no`), so the `btrfs-rollback` initramfs hook implements a recovery gesture using only the power cord:

1. **Trigger:** plug the device in, wait until it has **booted into the system (the app is on screen), or at least 15 seconds** after power-on, then cut power (unplug). Repeat until **5 consecutive unclean cuts** have accumulated, with each boot-to-boot gap at most **120 seconds**. Do **not** cut power earlier: the boot stamp is written by the initramfs hook several seconds after firmware POST/loader, so an earlier cut is not counted (and, right after a clean shutdown, does not clear the clean-shutdown flag).
2. On the next boot the hook arms a one-shot boot of `factory_reset.conf` plus a one-shot menu timeout and reboots: `systemd-boot` shows the menu with **FF1 - Factory Reset** selected and a **60-second countdown** on screen.
3. **Wait out the countdown** to run the factory reset (`rollback=factory` initramfs path). **Pull power during the countdown to cancel:** `systemd-boot` consumes both one-shot EFI variables the moment the menu is shown, so the next boot is a normal boot.

### Counting rules

All state lives in `@snapshots/.recovery/` on the btrfs top level, surviving every subvolume rotation:

- Only **unclean** cuts count. `clean-shutdown-marker.service` writes a flag on every orderly shutdown, so app- or watchdog-initiated `systemctl reboot` and normal poweroffs break the chain.
- A boot-to-boot gap over **120 seconds** breaks the chain, so isolated power outages never accumulate.
- The gesture is disabled when the RTC is before **2025**: a dead CMOS battery would otherwise make outages weeks apart look seconds apart.

### Accepted residual risks (issue #122)

- **Unattended trigger:** an extreme power event matching the exact cadence (5 cuts, each boot living long enough to stamp, ≤120 s gaps) resets an unattended device after the uncancelled countdown. Judged rare after excluding clean reboots and utility-recloser timing.
- **No claim protection:** after a factory reset the device can be claimed by anyone; server-side protection can be added later without a firmware change.
- **Recovery is a wipe:** setup, claim, controller grants, and the offline artwork cache are lost and must be rebuilt.
- **Unbootable kernel/initramfs:** a broken kernel or initramfs takes the gesture down with it (no self-service recovery).
