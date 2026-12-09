# Snapshot System v2 — Technical Reference

This document describes how the FFOS snapshot system v2 works: subvolume layout, OTA updates, factory reset, recovery updates, and boot-time rollback. It is intended for developers and operators who need to understand or modify these flows.

---

## Summary

Snapshot system v2 has three main characteristics:

1. **Root subvolume under `@snapshots/@`** — The live root filesystem is `@snapshots/@` instead of a top-level `@`. All snapshot and candidate subvolumes live under `@snapshots/`, which simplifies atomic renames and keeps a single hierarchy.

2. **One-shot candidate boot** — OTA and factory reset do not change the btrfs default subvolume before reboot. They create a candidate subvolume and a one-shot boot entry (`bootctl set-oneshot`). The next boot uses that entry once; if the candidate fails to boot, the following reboot uses the default entry and the known-good root. The btrfs default is only updated after a successful boot from the candidate (see Post-boot promotion).

3. **Recovery update service** — A background timer runs `feral-recovery-update.sh`, which downloads a server-advertised recovery image and installs it as `@snapshots/@recovery_candidate`. Factory reset prefers this candidate when present, so devices can receive a newer recovery image without a full reinstall.

**V1 vs v2 (high level)** — In v1, the root was a top-level `@`, and OTA/factory reset set the btrfs default to the new subvolume before rebooting (no one-shot, no staged boot files). v2 keeps the default unchanged until the candidate has booted successfully and uses a one-shot boot entry plus staged kernels for safe fallback.

---

## Subvolume Layout (v2)

On a v2 system the btrfs layout is:

```
btrfs top-level (subvolid=0)
├── @log                       # bind-mounted as /var/log
├── @pkg                       # bind-mounted as /var/cache/pacman/pkg
└── @snapshots
    ├── .tailscale             # optional owner access; outside root snapshots
    ├── @                      # default subvolume; live root filesystem
    ├── @factory_reset         # factory reset image (from initial install)
    ├── @recovery_candidate    # optional; newer recovery image from recovery update
    ├── @ota_new               # transient; OTA candidate (removed after promotion or cleanup)
    └── @factory_reset_new    # transient; factory reset candidate (removed after promotion or cleanup)
```

- **Default subvolume** is always `@snapshots/@` on v2. Boot loader entries that do not specify `rootflags=subvol=...` use this default.
- **Transient subvolumes** (`@ota_new`, `@factory_reset_new`) exist only while an update or factory reset is in progress; they are either promoted to `@snapshots/@` or deleted during cleanup.

**V1 layout (legacy)** — On v1, the default subvolume was top-level `@`, and `@snapshots/` contained only `@factory_reset`, `@ota_new`, and `@factory_reset_new`. The rollback hook and install scripts detect v1 vs v2 via the marker file `var/lib/factory_reset/support_v2_root_snapshot` (present only in v2 images).

---

## Key Scripts and Components

| Component | Role |
|-----------|------|
| `feral-system-update.sh` | OTA: creates `@ota_new`, stages boot files, sets one-shot candidate boot, reboots |
| `factory_reset.sh` | Factory reset: chooses source (recovery candidate or factory_reset), creates `@factory_reset_new`, one-shot boot, reboots |
| `btrfs-subvolume-manager.sh` | Post-boot: promotes candidate to `@snapshots/@` or cleans orphans and failed recovery state |
| `feral-recovery-update.sh` | Background: downloads recovery image, installs as `@recovery_candidate` |
| `post-extraction.sh` | Shared chroot script: boot entries, mkinitcpio, pacman keys, cleanup (used by OTA and recovery update) |
| `btrfs-rollback` (initcpio) | Boot-time rollback when `rollback=factory` is in kernel cmdline; detects v1 vs v2 and targets the correct root subvolume |
| `support_v2_root_snapshot` | Marker file in the root fs indicating v2 layout; used by rollback and migration logic |

---

## OTA Update Flow

OTA is implemented in `feral-system-update.sh`. High-level sequence:

1. Mount btrfs top-level (subvolid=0).
2. Remove any existing `@snapshots/@ota_new`.
3. Create a writable snapshot: `@snapshots/@` → `@snapshots/@ota_new`.
4. **Free-space precheck** (ffos#124): refuse the update, before downloading, unless the filesystem has room for the rest of the ISO download, `@ota_new` growth estimated at 3.5 ISO sizes (rsync writes changed files as full new copies; matches the image workflows' disk budget), 128 MiB of boot staging, and a 5% reserve meant to keep usage under feral-watchdog's 95% disk-critical reboot line for the whole update. It is an estimate, not a guarantee. A short first measurement is re-checked every 10 s for up to 120 s before refusing, because btrfs returns freed space (e.g. the stale `@ota_new` deleted in step 2) lazily. The error (`Not enough free disk space for the update: ...`) is classified permanent by feral-controld's OTA gate (`otagate/classify.go`); keep the prefix in step. If the filesystem cannot be measured the check is skipped. Then download the release ISO and verify its signature.
5. Mount the ISO and its SquashFS. If live controller state exists and the mounted image cannot carry it (no `ota-control-state.sh`, or a `feral-controld` without the `feral-controld-control-v1` capability marker), refuse the update here, before the rsync (downgrade guard, feral-file#3551). Otherwise rsync the filesystem into `@ota_new` (with standard exclusions — see [What survives an OTA](#what-survives-an-ota)).
6. **Stage boot files** into `@ota_new/var/lib/ota_boot_staging` (vmlinuz, initramfs, ucode, loader, EFI). The live `/boot` is not modified yet.
7. Bind-mount that staging directory as `/boot` inside `@ota_new` and run **`post-extraction.sh`** in chroot (boot entries, mkinitcpio, pacman keys, etc.).
8. Copy the staged kernel and initrd into **`/boot/candidate/`** on the live ESP, so the current known-good kernel remains at `/boot/` and the new one sits alongside.
9. Write **`/boot/loader/entries/arch-candidate.conf`** with `rootflags=subvol=@snapshots/@ota_new` (and candidate kernel paths).
10. **Carry control state** (feral-file#3551): if any of `/home/feralfile/.state/control/`, `control.new/` or `control.retired` exists, stop the `feral-controld` user unit; make `@ota_new` mirror the live system for all three (see [What survives an OTA](#what-survives-an-ota)). The same stopped window carries controld's media observation store, `.state/media-health/` (ffos-user#392), best effort: it is mirrored too, but a failure on it is logged and the store dropped, never the update refused.
11. Run **`bootctl set-oneshot arch-candidate.conf`** (with TERM/INT/HUP ignored) so the next boot uses the candidate entry once.
12. Reboot.

While the update runs, `feral-updater.sh` (the caller of this script and of the pacman path, `feral-service-update.sh`) holds `/run/feral-updater.lock`. feral-watchdog (ffos-user) reads that lock from `/proc/locks` and defers its reboots and Chromium escalation until it is released, because the update's IO and disk use can trip them and the update ends in its own reboot. It caps one hold at 8 h, so a wedged update cannot disable recovery indefinitely. Keep the lock path, and keep it held across both children until each has requested its reboot. controld's boot OTA gate no longer stops the watchdog around the update.

The btrfs default subvolume remains `@snapshots/@` throughout. Only after a successful boot from `@ota_new` does the subvolume manager promote it (see Post-boot promotion).

To install a specific signed ISO over OTA, run the updater as root with its HTTPS URL.

```bash
sudo /root/scripts/feral-updater.sh --image https://updates.example.com/download/FF1-3.2.4.iso
```

The updater uses the same lock, download, signature verification, state carry, and one-shot boot as a scheduled full-image OTA. The signature must be available at the ISO URL with `.sig` appended. A successful update reboots the device. The installed image supplies the branch and endpoint for future scheduled updates.

**V1 difference** — In v1, OTA wrote boot files directly to `/boot`, updated mkinitcpio in chroot, and set the btrfs default to `@ota_new` before rebooting. v2 defers writing to `/boot` until after a successful candidate boot and uses a one-shot entry so a bad update does not change the default.

### What survives an OTA

Step 5's rsync runs with `--delete`, so anything in the running system that the
release ISO does not also ship is removed from `@ota_new` — and once promotion
deletes the old `@`, that removal is permanent. Device state therefore survives
**only** if it is named in the exclusion list:

| Preserved | Why |
|---|---|
| `/etc/fstab`, `/etc/machine-id`, `/etc/hostname`, `/etc/ssh/ssh_host_*` | Per-device identity; a reissued host key or machine-id breaks existing trust. |
| `/etc/NetworkManager/system-connections/*` | Saved Wi-Fi profiles; losing them strands the device offline. |
| `/var/lib/systemd/random-seed` | Per-device entropy seed. |
| `/home/feralfile/.cache` | Protected for feral-controld's offline artwork blob store at `offlineCache.rootDir` (itself bounded by `maxDiskBytes`, 80 GB). Expensive to rebuild — every item re-downloads and software artworks re-capture through headless Chromium. The whole XDG cache directory inherits this protection; see below. |
| `/home/feralfile/.config/chromium` | Kiosk browser profile. |
| `/home/feralfile/.logs`, `/home/feralfile/.state` | Diagnostics and daemon state, including `failed_recovery_version` and controld's owner-set records: the device name and the DP-1 signature verification mode (`signature-verification.json`, `silent`/`notify`/`strict`). Losing the latter would silently drop an owner's `strict` choice back to the `notify` default on every update. `.state/control`, `control.new` and `control.retired` are carried live, and `.state/media-health` best effort; see below. |

**`.state` is the copy from the start of the OTA, except controld's control state.**
The exclusion protects the `.state` that `@ota_new` inherited from the
snapshot taken at step 3, before the download. Anything written to `.state`
during the download and install is lost on promotion. For
`/home/feralfile/.state/control` (feral-controld's controller grants and
replay counters, ffos-user `docs/ff1-control-v1.md` section 8) that would
bring back a controller revoked during the update and make an accepted
request replayable again. Two siblings belong to the same state:
`.state/control.new/` (a new identity mid-creation, renamed into `control/`
atomically) and `.state/control.retired`, the factory-reset tombstone.
Factory reset writes the tombstone durably *before* deleting `control/`, and
while it exists controld forces a locked policy. Carrying it keeps a reset
that was interrupted by the update locked afterwards; losing it would let the
candidate come up with `control/` gone and no lock, as a fresh device.

Only these three are carried live and strictly. One more path rides the
same stopped window **best effort**: `.state/media-health/`, feral-controld's
media observation store (ffos-user#392, `docs/media-health.md` there), a
bbolt database of per-source media verdicts and play history. Its loss costs
re-probing, never correctness, so the trade-off is the reverse of
`control/`: it is mirrored (copied when live, removed from the candidate when
not) when that works, and any failure on it (a stat error, a symlink, a copy
that fails, a controld that would not stop when only this store is live) is
logged as a warning, the store is dropped from the candidate, and the update
goes on. The downgrade guard and the pre-download stop check ignore it. The
other files in `.state` (`controld.state`, `content-policy.json`,
`signature-verification.json`, ...) still revert to their start-of-OTA copy.

So step 10 carries all three **live**: as the last step before arming,
`carry_control_state` (`root/scripts/ota-control-state.sh`) stops the
`feral-controld` user unit (through `runuser -u feralfile ... systemctl
--user`) if any of the three exists on the running system, so nothing writes
to them again. Then, for each path, the candidate mirrors the live system:
a live directory is copied in with `rsync -a --checksum --delete` and the
live tombstone with `rsync -a` after removing the candidate's (mode and
ownership kept); a path absent on the running system is removed from the
candidate (a stale copy from the start snapshot would resurrect a deleted
grant store or a finished reset's tombstone). When none of the three exists
live or in the candidate, nothing is touched. `--checksum` matters for the
directories: `grants.json` is rewritten at the same size on every request
and mtimes have 1 s resolution, so rsync's default size+mtime quick check
could skip a write made in the same second as the start snapshot.

"Absent" means `ENOENT` and nothing else: each path is classified with
`stat`, and any other error (EIO, EACCES, ENOTDIR, ...) fails the carry
before arming, because treating an unreadable grant store or tombstone as
gone would delete the candidate's copy and boot the update unlocked.

Both sides of the copy are owned by feralfile, so neither is trusted as a
path. Live side: before the stop, the live `.state` must `realpath` to
exactly `/home/feralfile/.state`, and each live entry is re-checked for a
symlink immediately before its copy; either refuses the carry. Candidate
side: before any write or `rm`, the candidate's `.state` must resolve
(`realpath -m`) inside the candidate root. Within it, `rm` never follows a
link; the tombstone entry is always removed before it is copied; a directory
entry is removed first if it is a symlink or not a directory, and a real
directory is updated in place by `rsync --delete`, which does not follow
symlinks inside it. These checks guard against bugs and stray links, not
against feralfile itself: feralfile has passwordless sudo, and a
check-then-copy window remains, so they are not a privilege boundary.

If the update fails after the stop and before the candidate is armed, the
EXIT trap starts controld again (`start --no-block`, as `.start-services.sh`
does for this Type=notify unit). After arming, controld stays stopped until
the reboot, because writes it accepted then would be dropped by the candidate
boot; for the same reason nothing after arming is allowed to abort the script
(errexit and the ERR trap are switched off, cleanup is best-effort) and, on
a device whose controld was stopped, a failed `systemctl reboot` falls back
to `systemctl reboot --force`, then `reboot -f` (a device without control
state reports the failed reboot and stays up, as before). Arming itself runs with `TERM`, `INT` and `HUP` ignored, so a
signal cannot land between `bootctl set-oneshot` and the point where the
script stops owing controld a restart. If `bootctl set-oneshot` fails, the
script clears any oneshot (`bootctl set-oneshot ''`) and takes the abort
path, which restarts controld, only when that clear succeeds. If the clear
fails too, the candidate may still be armed, so with controld stopped the
script continues to the reboot as if armed (logging both failures).

If the carry's own stop fails after the download (the pre-download check
passed), it logs `Control state carry failed: feral-controld did not stop`,
which otagate classifies as permanent: the condition is not momentary and a
retry would only download the image again.

Accepted gap: nothing restarts controld if the script is killed with
SIGKILL after the stop, or if every reboot form fails after arming.
`Restart=always` does not undo an explicit stop and feral-watchdog only
reports it, so the device stays up without controld (its provisioning and
control path) until it is power-cycled.

**Downgrade guard.** Right after the image's SquashFS is mounted (before
it is rsynced into `@ota_new`, and before controld is touched), the running
script refuses the update while any of the three control paths exists live
if the image has no `/root/scripts/ota-control-state.sh` (it would run its
own, older updater on the next OTA and lose or resurrect the state), or if
the image's `feral-controld` (read from its pacman database) does not
provide `feral-controld-control-v1` or cannot be read (a controld without
the protocol ignores `.state/control` and reopens the device). See
[Controld capability marker](#controld-capability-marker). The download is still spent: a
channel moved back to such a release costs every device with control state
one download per updater run until the channel moves forward. The log lines
all start with
`Refusing update: target image cannot carry controller state`, followed by
the reason in parentheses, and feral-controld's `otagate/classify.go` treats
that prefix as permanent; keep the two in step. A stat error on the image's
`ota-control-state.sh` logs `Cannot stat target image path ...`, which
otagate leaves unclassified, i.e. permanent. Nothing has been stopped at
that point, so the exit owes no restart.

**Pre-download stop check.** Before the download, when control state exists
live, the script asks feralfile's user manager for controld's state
(`systemctl --user show`); if the manager does not answer while a
feral-controld process still runs, the carry could not stop it, so the
script fails now with the same `Could not stop feral-controld` prefix
(transient in `otagate/classify.go`) instead of after a full download.

**Contract with feral-watchdog (ffos-user): `/run/feral-controld-ota-stop`.**
Immediately before stopping controld, the step creates this marker (empty,
root-owned, mode 0644, written to a temp file and renamed into place).
feral-watchdog suppresses its "controld inactive" report only while the
marker exists **and** `/run/feral-updater.lock` is held, so the deliberate
stop is not reported as an outage while a real one still is. The marker is
removed by the restore path once controld has been started again (also after
a refused stop, and also if that start fails, so a genuine failure is still
reported). It is never removed after arming: controld stays stopped until the
reboot, and the reboot clears `/run`. If the marker cannot be created the
update continues (the cost is a spurious report); that line is logged at
`[INFO]`, because otagate fails the run on any `[ERROR]` line. Keep the path in step with
the watchdog. Accepted gap: after arming, `feral-updater.sh` releases the
lock as soon as `systemctl reboot` returns, while shutdown is still running,
so the watchdog may emit one "controld inactive" report during that final
shutdown. `scripts/test-ota-control-state.sh` (run by
`scripts/verify.sh`) pins the helper and its placement.

Factory reset and reflash **erase** all three (`control/`, `control.new/`,
`control.retired`): factory reset (and the
initramfs `btrfs-rollback` hook) replaces the whole root with `@factory_reset`
/ `@recovery_candidate`, a recovery candidate is rebuilt from the ISO with no
`.state` exclusion, and the installer creates no control state, so none of
those roots ever holds it. ffos-user's factory reset also writes the
tombstone and deletes `control/` itself before starting the reset unit; the
root a completed reset boots has no tombstone. The reflash evidence
preserver (`ff1-preserve-evidence.sh`, ffos#170) copies only `.logs` and
`.state/vmagent_queue`.

As with the cache below, the running system's script decides: the first OTA
that ships this step still runs the old script, which is harmless because
firmware without this step has no control state.

**Release-ordering constraint.** That "harmless" holds only while no image
without this carry step ever runs with secure control on. No image that
lacks it may ship with `control.enabled=true` in its `controld.json`,
including images rebuilt from older tags with `build-image-from-tags.yml`:
such a device would create control state and lose it (or resurrect revoked
grants) on its next full-image OTA, because the old script decides. The
image workflows enforce this: after the `controld.json` overlay they strip
`.control` (`del(.control)`) whenever the checked-out ffos ref lacks
`ota-control-state.sh` or the ffos-user ref lacks
`components/feral-controld/control/` (a pre-protocol controld), and log
which branch they took; a missing ffos-user checkout fails the build.
`scripts/verify.sh` pins that gate in all three. In
`pure-build-image-to-cf.yml` controld comes from the branch's package
repository, not from that checkout, so there the ffos-user check only
reflects the ref; the device-side marker check below covers it. An old image that only
gets a newer controld through the package rail (`feral-service-update.sh`)
never creates control state, because `controld.json` is written only at
image build. That argument does not cover a *downgrade*: a device that
already holds control state and moves to an older image keeps that state
and can then run a current controld via the package rail, with the old
updater deciding its next OTA. That is why the downgrade guard above
refuses such an update. The package rail itself holds `feral-controld`
back when control state exists live and the repository build does not
provide `feral-controld-control-v1` (or cannot be read), or when a control
path cannot be classified (stat error: counts as present, §8.1); the other
packages still update.

**Reset images and legacy retirement (feral-file#3551).** A
factory reset boots `@factory_reset` or `@recovery_candidate`, and units
still in their boxes boot their install image; any of those can be
pre-G3 firmware, which withholds its claim QR until the legacy
relayer issues it a topic. The legacy relayer is shut down in one step (its
worker is deleted) only once both of ffos-user `docs/ff1-control-v1.md`
§15.4's gates hold; the reset image is an input to Gate B (devices), not a
separate retirement stage. Before that, a human raises
`update_recovery_version` to a G3 image (the recovery update service then
installs it as `@recovery_candidate`), and shelf stock is reflashed with G3.
Whenever it runs with the btrfs top level mounted,
`feral-recovery-update.sh` writes the version a reset would boot (the
`@recovery_candidate` if installed, else `@factory_reset`) to
`/home/feralfile/.state/reset_target_version`; feral-controld exports it as
`reset_target_version_info`, and Gate B requires it to be G3 or newer for
nearly all devices (a missing file reads `unknown`, which counts as older). Both
updaters decide whether the device is online through `internet-check.sh`
(TCP 443 to the Google resolvers, then to mainland-China resolvers, then
the old ping), never a
ping of `8.8.8.8` alone, which skipped every update on mainland networks. The image workflows also refuse a `controld.json` with no
`.relayV2.endpoint` for any ffos-user ref that carries the v2 relay client
(`relaywire/`), inside the same pinned control-gate block. Separately, once a channel ships dual-stack
firmware (legacy relayer plus the v2 relay, ffos-user `docs/ff1-control-v1.md`
§7.2) it is never moved back below it: the capability marker proves only
that the image carries `control/`, and a controller registered without a
topic would be stranded off the LAN on older firmware.

<a id="controld-capability-marker"></a>**Controld capability marker.** The
component builds (`build-components.yaml`, `manual-build-components.yaml`,
`build-image-from-tags.yml`) add `provides=('feral-controld-control-v1')` to
the feral-controld package exactly when the ffos-user checkout contains
`components/feral-controld/control/`; `scripts/verify.sh` pins it. On a
device that holds control state, both the OTA guard and the package rail
require that marker and ignore the version: `pkgver` is the operator-typed
`version` input and says nothing about the protocol, so a pre-protocol ref
built with a higher number would otherwise pass. Runbook consequences:

- A pre-protocol controld can never reach a device that holds control state,
  through an image or the package rail, whatever its version.
- Rolling controld back on the package rail is allowed only to a build that
  carries the marker (any protocol-capable ref). Such a rollback still needs
  a version `pacman` sees as different, since `pacman -S --needed` skips an
  equal one and installs a lower one with a warning.
- Once a device has run a control-enabled release, it cannot OTA to an image
  without the carry step or the marker except through a factory reset.
- Packages and images built before the marker existed carry the protocol
  but not the marker. Before any control-enabled image ships on a channel,
  rebuild and push `feral-controld` on that channel from a marker-emitting
  workflow; otherwise devices that already hold control state (lab and
  staging) hold controld on the package rail and refuse those images.
- The same builds refuse a feral-controld checkout that has the device-ID
  relay client (`components/feral-controld/relaywire/`) but no `control/`:
  such a daemon would dial the open v2 relay with no authority behind it and
  run plaintext commands from anyone who knows the device ID.
- Forcing a fleet floor for this work (for example before the legacy relayer
  is turned off) uses `min_runtime_version`, the `update_min_version` input of
  `build-image-to-cf.yml`, which makes devices below it update. Never use
  `min_upgradeable_version` (the `update_required_version` input) for this:
  devices below it are told they need a USB reflash and stop auto-updating.

`/home/feralfile/.cache` is excluded as a whole directory rather than as
`.cache/offline-artworks`, because rsync only protects paths it is told to
exclude: a child-only rule leaves the parent unprotected and absent from the
ISO, so every update would log `cannot delete non-empty directory`.

The consequence is that the **entire XDG cache directory now persists by
default** — mesa's shader cache, fontconfig, and anything else a package writes
under `~/.cache`, not just the blob store. That is safe for today's contents
(mesa keys entries by driver build-id and fontconfig by version+mtime, so both
self-invalidate), but it inverts the default. `post-extraction.sh` explicitly
deletes `.cache/offline-artworks-headless-profile` and `.cache/chromium`, and
that list is an **allowlist-by-exception**: anything new written under
`~/.cache` that must not outlive an update has to be added to it.

**Constraint:** `offlineCache.rootDir` (written by the image-build workflows,
defaulted in ffos-user's `offlinecache/bootstrap.go`) must stay under
`/home/feralfile/.cache`. Relocating it outside that directory reinstates the
wipe, and the symptom is silence rather than a failure — which is why
`scripts/verify.sh` pins both halves of the invariant (the exclusion entry, and
`rootDir`'s prefix in every workflow that configures `offlineCache`) and fails
the build if they drift apart.

Factory reset and recovery deliberately do **not** preserve the blob store:
both restore from `@factory_reset` / `@recovery_candidate`, which are built from
the pristine ISO and have never contained it.

**Fielded-device note:** the exclusion list comes from the script on the
*running* system, so the first OTA that ships this change still clears the
cache; every OTA after it preserves.

**There is no implicit cache expiry any more.** `offlinecache` has no TTL and no
revalidation — `capturedAt` is recorded on every item record but is only ever
read to pick the oldest entry for disk-budget eviction, never to expire one. A
full-image OTA used to be a guaranteed periodic flush of the whole cache; it no
longer is. A stale record (an artwork republished at the same source URL) or a
subtly bad capture that would previously have self-healed at the next update now
persists until the controller issues `clearPlaylistItemCache` /
`clearPlaylistCache` or the disk budget evicts it. This is the accepted cost of
the change, not an oversight.

---

## Post-Boot Promotion (Btrfs Subvolume Manager)

`btrfs-subvolume-manager.sh` runs early in boot. It decides what to do based on the **current root subvolume** (where the system booted from).

### Booted from a candidate (`@ota_new` or `@factory_reset_new`)

Promotion path:

1. **(OTA only)** Create `/etc/FF_OS_OTA_AUTO_TEST` for any post-update checks.
2. **Deploy staged boot files** from the snapshot (`var/lib/ota_boot_staging` or `var/lib/factory_reset_boot`) to the live `/boot` (rsync with delete).
3. Mount btrfs top-level.
4. Delete the existing `@snapshots/@` subvolume (old root).
5. **(Migration)** If an old top-level `@` exists (v1 remnant), delete it.
6. **Rename** the candidate into place: `mv @snapshots/@ota_new` (or `@factory_reset_new`) **→** `@snapshots/@`. This is a metadata-only rename; no data copy.
7. Set `@snapshots/@` as the default subvolume.
8. **(Factory reset only, when recovery candidate was used)** Promote `@recovery_candidate` to `@factory_reset` (rename) and remove the old `@factory_reset` if present.
9. Remove `/boot/loader/entries/arch-candidate.conf` and `/boot/candidate/`.
10. Exit; **no reboot**. The system is now running from the new `@snapshots/@` with the new kernel already in use.

**V1 difference** — In v1, promotion created a new `@` by snapshotting the candidate and then deleting the candidate; the default was switched to that new `@` and a reboot was required. v2 uses a single rename and deploys boot files in place, so no second reboot is needed.

### Booted from `@snapshots/@` (normal boot or fallback)

Cleanup path:

1. Mount btrfs top-level.
2. Delete any orphaned `@ota_new` or `@factory_reset_new` (e.g. after a failed or abandoned update).
3. If a recovery candidate was tried and failed (marker `/var/lib/recovery_update/attempted`): record the failed version in `/home/feralfile/.state/failed_recovery_version` (falling back to reading the version from the `@recovery_candidate` snapshot's `ff1-config.json` if the marker is empty), delete `@recovery_candidate`, clear the marker.
4. Remove `arch-candidate.conf` and `/boot/candidate/`.

This keeps the system in a consistent state after a failed candidate boot (one-shot expired, next boot used default `@snapshots/@`).

### Booted from any other subvolume

The script logs a warning and does nothing; manual intervention may be required.

---

## Factory Reset Flow

Factory reset is implemented in `factory_reset.sh`. Sequence:

1. Mount btrfs top-level.
2. Remove any existing `@snapshots/@factory_reset_new`.
3. **Choose source:** if `@snapshots/@recovery_candidate` exists, use it; otherwise use `@snapshots/@factory_reset`.
4. Create snapshot: source → `@snapshots/@factory_reset_new`.
5. If the source was `@recovery_candidate`, create marker files so post-boot logic can promote `@recovery_candidate` to `@factory_reset` and track failures (see Post-boot promotion and Recovery update).
6. Stage boot files from the source into **`/boot/candidate/`** (same pattern as OTA).
7. Write **`arch-candidate.conf`** with `rootflags=subvol=@snapshots/@factory_reset_new` and candidate kernel paths.
8. **`bootctl set-oneshot arch-candidate.conf`** and reboot.

If the factory reset candidate fails to boot, the next boot uses the default entry (`@snapshots/@`). The subvolume manager then cleans up the failed candidate and records the version so the recovery update service does not reuse it.

**V1 difference** — In v1, factory reset always used `@factory_reset`, wrote boot files directly to `/boot`, and set the btrfs default to `@factory_reset_new` before rebooting. v2 adds recovery candidate as a source and uses the same one-shot + staged boot pattern as OTA.

---

## Recovery Update Flow

The recovery update service (`feral-recovery-update.sh`) runs on a timer. It fetches a **recovery_version** and **recovery_image_url** from the same API used for OTA (e.g. version-info or latest endpoint) and, when appropriate, installs that image as `@snapshots/@recovery_candidate`. Factory reset then prefers this candidate over the original `@factory_reset`.

Rough sequence:

1. **Preconditions:** OTA updater not running (flock / service check), network up, API returns a recovery version and URL.
2. Mount btrfs top-level.
3. **Skip if:** recovery version equals the factory reset version (read from `@factory_reset/home/feralfile/ff1-config.json`), equals the recovery candidate version (read from `@recovery_candidate/home/feralfile/ff1-config.json`), or equals a previously failed version (stored in `/home/feralfile/.state/failed_recovery_version`).
4. Remove any leftover `@recovery_candidate_old` or `@recovery_candidate_new`.
5. Snapshot `@factory_reset` → `@recovery_candidate_new`.
6. Download the recovery ISO and signature; verify signature.
7. Mount ISO and SquashFS; rsync into `@recovery_candidate_new`; extract and store boot files in the snapshot.
8. Bind-mount boot dir and run **`post-extraction.sh`** inside `@recovery_candidate_new`.
9. **Atomic swap:** rename `@recovery_candidate` → `@recovery_candidate_old`, `@recovery_candidate_new` → `@recovery_candidate`, then delete `@recovery_candidate_old`.

**Conflict avoidance** — The OTA updater stops the recovery update service before running. The recovery script also checks the OTA lock and skips if an OTA is in progress. Both use flock to prevent concurrent runs of the same script.

---

## Boot-Time Rollback (initcpio hook)

The `btrfs-rollback` initcpio hook runs on **every** boot and has two jobs:

1. **Power-cycle factory-reset gesture** (normal boots): it appends a boot
   timestamp to `@snapshots/.recovery/boot_stamps` on the btrfs top level and
   evaluates the chain. Five consecutive *unclean* power cuts (no
   `clean_shutdown` flag from `clean-shutdown-marker.service`, every
   boot-to-boot gap ≤ 120 s) arm `LoaderEntryOneShot=factory_reset.conf` and
   `LoaderConfigTimeoutOneShot=60`, then reboot into the systemd-boot menu:
   a 60-second on-screen countdown into factory reset that a power pull
   cancels (the one-shot EFI variables are consumed when the menu is shown).
   The gesture state lives outside every rotated subvolume, self-heals on
   corruption, is skipped when the RTC is obviously wrong (dead CMOS
   battery), and fails open into a normal boot on any error. See
   DEVICE_LIFECYCLE.md "Power-cycle factory reset" and issue #122.

2. **Factory rollback** when the kernel command line contains
   **`rollback=factory`** (from the factory reset boot menu entry, whether
   selected by the gesture above or staged by `factory_reset.sh`). It
   restores the root filesystem from the factory reset snapshot and restores
   `/boot` from the snapshot's backup. The rollback boot itself is excluded
   from gesture counting.

Sequence:

1. Parse `rollback=` to determine the source snapshot (e.g. factory reset snapshot).
2. Mount the btrfs top-level at `/run/rollback`.
3. **Detect v1 vs v2:** look for `support_v2_root_snapshot` inside the source snapshot. If present, **target_root** is `@snapshots/@`; otherwise **target_root** is `@` (v1).
4. Delete the existing target_root subvolume.
5. Snapshot the source snapshot into target_root.
6. Set target_root as the default subvolume.
7. Restore `/boot` from the backup stored inside the target_root (e.g. `var/lib/factory_reset_boot`).
8. Unmount and continue boot.

This keeps v1 devices (root at `@`) and v2 devices (root at `@snapshots/@`) working with the same hook.

---

## Post-Extraction Script

`post-extraction.sh` is the shared script run inside a newly populated root (OTA snapshot or recovery candidate). It is invoked by `feral-system-update.sh` and `feral-recovery-update.sh` with the root device as an argument. It:

- Removes test/development files (the live ISO's root shell scripts) and stale Chromium cache state
- Sets the environment (e.g. "live"); no getty autologin is written (see `docs/BOOT_DISPLAY_AND_CONSOLE.md`)
- Writes `/boot/loader/loader.conf` and entries (`arch.conf`, `factory_reset.conf`, and the `ff1_factory.conf` test entry) with `ff1_write_boot_set` from `/root/scripts/ff1-boot-options.sh` (the same writer the installers use), with the correct PARTUUID and the shared kernel options
- Configures mkinitcpio (including the btrfs-rollback hook) and runs `mkinitcpio -P`
- Initializes pacman keys and FeralFile package key; runs `pacman -Syy`
- Sets TPM udev rules and group membership
- Applies systemd presets

The caller is responsible for bind-mounting the correct boot or staging directory as `/boot` before chrooting.

---

## Boot Loader Layout (ESP)

Typical layout under the ESP mount (`/boot`):

- **loader/loader.conf** — default entry `arch.conf`, timeout 0.
- **loader/entries/arch.conf** — main entry; boots the default subvolume `@snapshots/@` (known-good root and kernel).
- **loader/entries/factory_reset.conf** — adds `rollback=factory` and boots the default subvolume so the initcpio hook can perform rollback.
- **loader/entries/ff1_factory.conf** — the factory test: boots the default subvolume into `ff1-burnin.target` (see `docs/BOOT_DISPLAY_AND_CONSOLE.md`). Menu only. Picked at the reboot an OTA armed, one uses up the candidate one-shot; the next normal boot then drops the orphaned `@ota_new` and the update comes back at the next window. A factory reset restores the boot set saved at install time, so on a unit installed before this entry existed, a reset brings back the boot set of that time (no factory entry, the single `ff1_burnin.conf`, or the three `ff1_factory_{panel,hardware,fields}.conf`; each of those opens the same factory test menu) until the next OTA.
- **loader/entries/arch-candidate.conf** — created by OTA or factory reset; points to the candidate subvolume and **/candidate/** kernel/initrd. Present only transiently; removed by the subvolume manager after promotion or cleanup.
- **vmlinuz-linux**, **initramfs-linux.img**, **intel-ucode.img** — current deployed (known-good) kernel.
- **candidate/** — directory created during OTA or factory reset; holds the new kernel/initrd until promotion or cleanup.

The one-shot mechanism uses `bootctl set-oneshot arch-candidate.conf`, so the next boot uses the candidate once; after that, the default entry is used again unless another one-shot is set.

---

## Safety Model

- The **btrfs default subvolume** is only changed **after** a successful boot from a candidate, when the subvolume manager renames the candidate to `@snapshots/@` and sets it as default.
- Until then, the default remains `@snapshots/@`. The candidate is booted only via the **one-shot** entry. If that boot fails (panic, hang, or failure before the manager runs), the next reboot uses the default entry and the known-good root; the subvolume manager then cleans up the orphaned candidate and any recovery failure state.

```
                    ┌──────────────┐
                    │  OTA / Reset │
                    │  prepares    │
                    │  candidate   │
                    └──────┬───────┘
                           │
                  bootctl set-oneshot
                           │
                    ┌──────▼───────┐
                    │   Reboot     │
                    └──────┬───────┘
                           │
              ┌────────────▼────────────┐
              │  Boot candidate (once)  │
              └────────────┬────────────┘
                           │
                 ┌─────────▼─────────┐
           ┌─YES─┤  Boot successful? ├─NO──┐
           │     └───────────────────┘     │
           │                               │
    ┌──────▼──────┐                 ┌──────▼───────┐
    │  Promote    │                 │  Next boot:  │
    │  candidate  │                 │  one-shot    │
    │  → @        │                 │  expired →   │
    └─────────────┘                 │  fallback to │
                                    │  @snapshots/@│
                                    └──────┬───────┘
                                           │
                                    ┌──────▼───────┐
                                    │    Cleanup   │
                                    │    orphans   │
                                    └──────────────┘
```

## Optional owner access

Tailscale identity is stored outside the root snapshots and is erased by both
factory-reset paths. Its installation marker rides the existing `.state` OTA
exclusion. See [owner access](OWNER_TAILSCALE.md#persistence-and-failure-ordering)
for revocation ordering and the development-image validation requirements.
