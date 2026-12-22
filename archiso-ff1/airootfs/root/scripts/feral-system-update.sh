#!/bin/bash
set -euo pipefail

log_info() {
  local message="$1"
  echo "$(date '+%Y-%m-%dT%H:%M:%S%z') [INFO] id=$UNIQUE_ID message=\"$message\""
}

log_progress() {
  local percent="$1"
  local message="$2"
  echo "$(date '+%Y-%m-%dT%H:%M:%S%z') [PROGRESS] id=$UNIQUE_ID progress=$percent message=\"$message\""
}

log_error() {
  local message="$1"
  echo "$(date '+%Y-%m-%dT%H:%M:%S%z') [ERROR] id=$UNIQUE_ID message=\"$message\""
}

download_file() {
  local url="$1"
  local output="$2"
  local label="$3"

  log_info "Downloading $label"

  # Download with stall detection but no overall timeout.
  # For large OTA images (2-4GB), download time varies widely based on network:
  #   - Fast (100 Mbps): ~4 minutes
  #   - Moderate (10 Mbps): ~40 minutes
  #   - Slow (1 Mbps): ~400 minutes
  # Stall detection (--speed-time 60 + --speed-limit 1024) ensures we abort
  # if truly stuck, but allow slow-but-progressing downloads to complete.
  if ! curl \
    --silent \
    --show-error \
    --fail \
    --location \
    --connect-timeout 15 \
    --speed-time 60 \
    --speed-limit 1024 \
    "$url" \
    -o "$output"; then
    log_error "Failed to download $label."
    return 1
  fi

  return 0
}

trap 'code=$?; log_error "EXCEPTION ERR: LINE=$LINENO CMD=\"$BASH_COMMAND\""; exit $code' ERR

if [[ $# -lt 2 || -z "${1:-}" || -z "${2:-}" ]]; then
  echo "ERROR: Usage: $0 <endpoint-relative image path or HTTPS ISO URL> <update-id>"
  exit 1
fi

IMAGE_URL="$1"
UNIQUE_ID="$2"

# download_file_with_slow_retry (shared with feral-recovery-update.sh). Sourced
# after UNIQUE_ID is set because it logs through log_info/log_error.
if [[ ! -r /root/scripts/ota-download.sh ]]; then
  log_error "/root/scripts/ota-download.sh missing; cannot download the update"
  exit 1
fi
source /root/scripts/ota-download.sh

# carry_control_state / restore_controld_if_stopped (feral-file#3551): carries
# feral-controld's controller grants and replay counters live into the
# candidate. Sourced before the EXIT trap below, which calls into it.
if [[ ! -r /root/scripts/ota-control-state.sh ]]; then
  log_error "/root/scripts/ota-control-state.sh missing; cannot carry control state"
  exit 1
fi
source /root/scripts/ota-control-state.sh

CONFIG_FILE="/home/feralfile/ff1-config.json"
RELEASE_PK="/root/.ff1-release-public-key.pem"
ISO_MOUNT="/mnt/ota-iso"
SFS_MOUNT="/mnt/ota-sfs"
TMP_DIR="/var/tmp/ota"
ISO_FILE="$TMP_DIR/image.iso"
BOOT_MOUNT="/mnt/ota-boot"
NEW_ROOT="/mnt/ota-new-root"
BTRFS_TOP="/mnt/btrfs-top"
 
cleanup() {
  trap - ERR
  cd /

  # An exit before the candidate is armed must not leave feral-controld
  # stopped by carry_control_state. No-op unless it stopped it.
  restore_controld_if_stopped
  
  # Kill progress monitor if still running
  if [[ -n "${PROGRESS_PID:-}" ]]; then
    kill "$PROGRESS_PID" 2>/dev/null || true
  fi

  sync
  sleep 2
  umount -Rl "$NEW_ROOT" 2>/dev/null || true
  umount "$BTRFS_TOP" 2>/dev/null || true
  umount "$BOOT_MOUNT" 2>/dev/null || true
  umount -Rl "$SFS_MOUNT" 2>/dev/null || true
  umount -Rl "$ISO_MOUNT" 2>/dev/null || true
  rm -rf "$TMP_DIR"
}
trap cleanup EXIT
 
log_info "=== OTA Update: Snapshot-based Update with One-Shot Candidate Boot ==="
 
# --- Step 1: Load local config ------------------------------------------------
log_progress "0" "Getting device information..."

if [[ "$IMAGE_URL" != https://* ]]; then
  log_info "Loading config from $CONFIG_FILE"
  ENDPOINT=$(jq -r '.endpoint' "$CONFIG_FILE")
  IMAGE_URL="$ENDPOINT$IMAGE_URL"
fi
 
log_progress "5" "Preparing update environment..."

# --- Step 2: Get root device and mount btrfs top-level -----------------------
log_info "Finding root device and mounting btrfs top-level..."
ROOT_DEV=$(findmnt / -no SOURCE)
ROOT_DEV="${ROOT_DEV%%\[*}"

# Create temporary mount point for btrfs top-level
mkdir -p "$BTRFS_TOP"
mount -o subvolid=0 "$ROOT_DEV" "$BTRFS_TOP"

# --- Step 3: Create snapshots for update -----------------------------------
log_info "Creating new snapshot @snapshots/@ota_new for update..."

# Remove old @snapshots/@ota_new if exists
if [[ -d "$BTRFS_TOP/@snapshots/@ota_new" ]]; then
  log_info "Removing existing @snapshots/@ota_new snapshot..."
  btrfs subvolume delete "$BTRFS_TOP/@snapshots/@ota_new"
fi

# Create new writable snapshot from current @snapshots/@
if btrfs subvolume snapshot "$BTRFS_TOP/@snapshots/@" "$BTRFS_TOP/@snapshots/@ota_new"; then
  log_info "Snapshot '@snapshots/@ota_new' created successfully."
else
  log_error "Failed to create snapshot '@snapshots/@ota_new'. Aborting."
  exit 1
fi

# Mount the new snapshot for updating
mkdir -p "$NEW_ROOT"
mount -o compress=zstd,noatime,subvol=@snapshots/@ota_new "$ROOT_DEV" "$NEW_ROOT"

# Control state (feral-file#3551): refuse now, not after the download, when
# the carry could not stop feral-controld. No-op without control state.
if ! check_controld_stoppable; then
  exit 1
fi

# --- Step 4: Download and extract new iso ------------------------------------
log_progress "10" "Downloading new iso..."
mkdir -p "$TMP_DIR"
 
TOTAL_SIZE=$(curl -sLI "$IMAGE_URL" \
  | tr -d '\r' \
  | awk 'BEGIN{IGNORECASE=1} /^content-length:/ {print $2}' \
  | tail -n1)

# Numeric, not just non-empty: it feeds the arithmetic below, where a garbled
# header would trip the ERR trap as a permanent "EXCEPTION ERR" instead of
# this transient failure.
if [[ ! "$TOTAL_SIZE" =~ ^[0-9]+$ ]]; then
  log_error "Failed to retrieve content length for image."
  exit 1
fi

log_info "Total file size to download: $TOTAL_SIZE bytes"

# --- Free-space precheck (ffos#124) -------------------------------------------
# Refuse an update that cannot fit, before spending the download on it. A
# device that runs out mid-update fails at ENOSPC halfway through the rsync
# into @ota_new, after a 2-4 GB download, and on the way there trips the
# watchdog's disk handler, which reboots at >95% usage (ffos-user#255).
#
# Budget, all on the one btrfs filesystem (/var/tmp and the snapshots share it):
#   - the rest of the ISO download. $ISO_FILE holds a partial download only
#     when an earlier run died without its EXIT trap (SIGKILL, power loss);
#     curl --continue-at resumes it, so only the remainder is new. (If the
#     server refused the resume, ota-download.sh would restart from zero and
#     this under-counts by the partial's size; the distribution Worker honors
#     Range since ffos#141, so that is a fallback path only.)
#   - growth of @ota_new: 3.5 ISO sizes. rsync runs without --inplace, so
#     every changed file is written as a full new copy beside the snapshot's
#     shared one, and the sfs is xz-compressed while btrfs stores zstd. The
#     image workflow's disk budget for the offline cache
#     (build-image-to-cf.yml, offlineCache.maxDiskBytes comment) counts
#     @ota_new at 3.4 GB for a 1.06 GB ISO; keep the two in step;
#   - 128 MiB for the boot image extracted into $TMP_DIR at step 7;
#   - a reserve of 5% of the filesystem, so that, if the growth estimate
#     holds, usage stays under the watchdog's 95% disk-critical line
#     (DISK_CRITICAL_THRESHOLD in components/feral-watchdog/disk.go) for the
#     whole update. A watchdog that predates the update gate
#     (ffos#124) would otherwise reboot this update at its peak, and the
#     post-update root would start inside ffos-user#255's reboot loop. Keep
#     the two in step.
#
# Still an estimate, not a guarantee: a release that rewrites more of the root
# than the budget assumes can still run out. Erring larger would block updates
# that would have fit, and the update is the device's way out.
#
# Wording is load-bearing: feral-controld's otagate/classify.go matches the
# "Not enough free disk space for the update" prefix and treats it as
# permanent. No double quotes in it: the runner's message= regex stops at one.
#
# A stale @ota_new deleted above is freed by btrfs's cleaner asynchronously,
# so wait for the subvolume deletion first. Best-effort and bounded (two
# minutes). Even after it returns, the freed space can lag in df; the
# re-check below covers that.
#
# Fail direction: if the filesystem cannot be measured, the check is skipped
# and the update proceeds as it did before this check existed. Refusing on a
# measurement failure would block every update for a reason unrelated to
# space.
timeout 120 btrfs subvolume sync "$BTRFS_TOP" >/dev/null 2>&1 || log_info "btrfs subvolume sync failed or timed out; free-space figure may be low"
PARTIAL_SIZE=$(stat -c %s "$ISO_FILE" 2>/dev/null || echo 0)
REMAINING_DOWNLOAD=$(( TOTAL_SIZE > PARTIAL_SIZE ? TOTAL_SIZE - PARTIAL_SIZE : 0 ))
# measure_fs sets FS_SIZE/FS_AVAIL in bytes, or leaves them empty.
measure_fs() {
  FS_SIZE="" FS_AVAIL=""
  local df_out
  if df_out=$(df --output=size,avail -B1 "$TMP_DIR" 2>/dev/null | tail -n1); then
    read -r FS_SIZE FS_AVAIL <<<"$df_out" || true
  fi
}
measure_fs
if [[ ! "$FS_SIZE" =~ ^[0-9]+$ || ! "$FS_AVAIL" =~ ^[0-9]+$ ]]; then
  log_info "Could not measure free disk space; skipping the free-space check"
else
  NEEDED=$(( REMAINING_DOWNLOAD + TOTAL_SIZE * 7 / 2 + 134217728 + FS_SIZE / 20 ))
  log_info "Free-space check: need $NEEDED bytes, have $FS_AVAIL bytes"
  # Re-measure before refusing. btrfs returns freed space lazily: on an FF1
  # bench, a stale @ota_new deleted at the top of this script (one pinning
  # 110 GB) still read as used ~10 s after `btrfs subvolume sync` returned,
  # and as free ~45 s later. A device that just freed space (that stale
  # snapshot, the pacman cache, the offline cache evicting) would otherwise
  # be refused, and the OTA gate latches that as permanent. Poll every 10 s
  # for up to 120 s and stop as soon as it fits; only the failing path
  # waits, and the watchdog defers recovery while the lock is held.
  if (( FS_AVAIL < NEEDED )); then
    log_info "Free-space check short; waiting up to 120 s for btrfs to return freed space"
    timeout 60 btrfs filesystem sync "$BTRFS_TOP" >/dev/null 2>&1 || true
    for _ in 1 2 3 4 5 6 7 8 9 10 11 12; do
      sleep 10
      measure_fs
      if [[ ! "$FS_AVAIL" =~ ^[0-9]+$ ]]; then
        log_info "Could not re-measure free disk space; skipping the free-space check"
        FS_AVAIL=$NEEDED
      fi
      (( FS_AVAIL >= NEEDED )) && break
    done
    log_info "Free-space re-check: need $NEEDED bytes, have $FS_AVAIL bytes"
  fi
  if (( FS_AVAIL < NEEDED )); then
    log_error "Not enough free disk space for the update: need $(( NEEDED / 1048576 )) MiB, have $(( FS_AVAIL / 1048576 )) MiB."
    exit 1
  fi
fi

# Background progress loop with speed tracking
PROGRESS_PID=""
(
  LAST_SIZE=0
  LAST_TIME=$(date +%s)

  while sleep 3; do
    if [[ -f "$ISO_FILE" ]]; then
      CUR_SIZE=$(stat -c %s "$ISO_FILE")
      CUR_TIME=$(date +%s)
      ELAPSED=$((CUR_TIME - LAST_TIME))
      DIFF=$((CUR_SIZE - LAST_SIZE))

      # Avoid division by zero
      if [[ $ELAPSED -gt 0 ]]; then
        SPEED_MBPS=$(awk "BEGIN { printf \"%.3f\", $DIFF / $ELAPSED / 1024 / 1024 }")
      else
        SPEED_MBPS="0.000"
      fi
      PERCENT=$(awk "BEGIN { printf \"%d\", (70 * $CUR_SIZE / $TOTAL_SIZE) + 10 }")
      [[ $PERCENT -gt 79 ]] && PERCENT=79
 
      if [[ $DIFF -eq 0 ]]; then
        log_progress "$PERCENT" "Downloading the update... waiting for network"
      else
        log_progress "$PERCENT" "Downloading the update... ($SPEED_MBPS MB/s)"
      fi

      LAST_SIZE=$CUR_SIZE
      LAST_TIME=$CUR_TIME
    fi
  done
) &
PROGRESS_PID=$!

# Download the ISO with slow-speed reconnect mitigation. A failure here is not
# retried by this script: it exits with "Failed to download OTA image.", which
# feral-controld's OTA gate classifies as transient and retries by re-running
# this whole script.
download_file_with_slow_retry "$IMAGE_URL" "$ISO_FILE" "OTA image"

kill "$PROGRESS_PID" 2>/dev/null || true

# Download signature file
log_progress "80" "Verifying download integrity..."

download_file "$IMAGE_URL.sig" "$ISO_FILE.sig" "signature file" || {
  log_error "Failed to download signature file."
  exit 1
}

if [[ -f "$ISO_FILE.sig" ]]; then
  log_info "Signature file downloaded successfully."
  if ! openssl dgst -sha256 -verify "$RELEASE_PK" -signature "$ISO_FILE.sig" "$ISO_FILE"; then
    log_error "Error: Signature verification failed for $ISO_FILE."
    exit 1
  fi
else
  log_error "Error: Signature file $ISO_FILE.sig not found after download."
  exit 1
fi

log_progress "83" "Extracting update package..."

mkdir -p "$ISO_MOUNT"
mount -o loop "$ISO_FILE" "$ISO_MOUNT"

# --- Step 5: Mount airootfs.sfs ------------------------------------------------
SFS_PATH="$ISO_MOUNT/arch/x86_64/airootfs.sfs"
if [[ ! -f "$SFS_PATH" ]]; then
  log_error "airootfs.sfs not found in image."
  exit 1
fi

log_info "Mounting SquashFS: $SFS_PATH"
mkdir -p "$SFS_MOUNT"
mount -t squashfs -o loop "$SFS_PATH" "$SFS_MOUNT"

# Downgrade guard (feral-file#3551): a device holding controller state must
# not move to an image that cannot carry it across ITS next OTA (that image's
# own feral-system-update.sh decides then). Checked on the mounted image,
# before the rsync into @ota_new, so a refusal does not pay for it.
# refuse_update_without_carry logs a permanent-class message for
# otagate/classify.go. controld has not been stopped yet, so this exit owes
# no restart.
if ! refuse_update_without_carry "$SFS_MOUNT"; then
  exit 1
fi

log_progress "85" "Installing update to new snapshot..."

# --- Step 6: Rsync selective update to NEW snapshot ---------------------------
# /home/feralfile/.cache is protected as a WHOLE directory so feral-controld's
# offline artwork blob store (offlineCache.rootDir, budgeted at 80 GB) outlives
# a full-image update. Rebuilding it is expensive: every item re-downloads and
# software artworks re-capture through headless Chromium. It was previously
# destroyed on every OTA by accident — the source SquashFS ships no .cache, so
# --delete removed it, and only the promotion of @ota_new made that permanent.
#
# Excluding the parent rather than .cache/offline-artworks is deliberate. rsync
# protects an excluded path from --delete, but a child-only rule leaves .cache
# itself unprotected and absent from the source, so rsync attempts to delete it,
# hits the protected subtree, and logs "cannot delete non-empty directory" on
# every update. That warning is non-fatal today, so a child-only rule would
# work — it would just rest on undocumented behaviour and add permanent log
# noise. Protecting the parent keeps this on rsync's documented contract.
#
# Trade-off, and the amendment hazard to know about: this protects the WHOLE
# XDG cache directory, not only the blob store. Everything under ~/.cache —
# mesa's shader cache, fontconfig, whatever a future package writes there —
# now outlives an OTA by default. Safe for today's contents (mesa keys entries
# by driver build-id and fontconfig by version+mtime, so both self-invalidate),
# but it inverts the default. post-extraction.sh's delete list is therefore an
# ALLOWLIST-BY-EXCEPTION, not an exhaustive account of what persists: anything
# new under ~/.cache that must not survive an update has to be added there.
#
# Must stay true: offlineCache.rootDir (set in the image workflow, defaulted
# in components/feral-controld/offlinecache/bootstrap.go) has to live UNDER
# /home/feralfile/.cache. Moving it elsewhere restores the wipe, and the symptom
# is silence — so scripts/verify.sh pins both halves of that invariant in CI.
# Factory reset still clears the cache as intended — factory_reset.sh restores
# from @factory_reset / @recovery_candidate, neither of which ever holds it.
log_info "Syncing filesystem into '@snapshots/@ota_new' snapshot..."
# Preserve shared CEF library and resource inodes on the destination.
rsync -aHAX --delete --info=progress2 \
  --exclude={"/dev/*","/.snapshots/*","/proc/*","/boot/*","/sys/*","/tmp/*","/var/tmp/*","/run/*","/mnt/*","/media/*","/live-efi/*","/lost+found","/etc/fstab","/etc/machine-id","/etc/hostname","/etc/ssh/ssh_host_*","/etc/NetworkManager/system-connections/*","/var/lib/systemd/random-seed","/home/feralfile/.cache","/home/feralfile/.logs","/home/feralfile/.state"} \
  "$SFS_MOUNT"/ "$NEW_ROOT"/

log_progress "90" "Preparing boot files..."

# --- Step 7: Stage boot files (don't touch live /boot yet) --------------------
# -y: a power cut in this step leaves the file behind, and without it 7z asks
# whether to overwrite, which fails the next update.
7z e -y "$ISO_FILE" "[BOOT]/Boot-NoEmul.img" -o"$TMP_DIR"

mkdir -p "$BOOT_MOUNT"
mount -o loop "$TMP_DIR"/Boot-NoEmul.img "$BOOT_MOUNT"

# Create boot staging directory in the new snapshot
BOOT_STAGING="$NEW_ROOT/var/lib/ota_boot_staging"
mkdir -p "$BOOT_STAGING"

# Copy boot files from ISO to staging directory
log_info "Staging boot files from ISO..."
rsync -a "$BOOT_MOUNT"/arch/boot/x86_64/vmlinuz-linux "$BOOT_STAGING"/vmlinuz-linux
rsync -a "$BOOT_MOUNT"/arch/boot/x86_64/initramfs-linux.img "$BOOT_STAGING"/initramfs-linux.img
rsync -a "$BOOT_MOUNT"/arch/boot/intel-ucode.img "$BOOT_STAGING"/intel-ucode.img
rsync -a "$BOOT_MOUNT"/loader "$BOOT_STAGING"
rsync -a "$BOOT_MOUNT"/EFI "$BOOT_STAGING"

umount "$BOOT_MOUNT"

# --- Step 8: Configure new snapshot using version-specific script -------------
log_progress "95" "Configuring new snapshot..."
POST_EXTRACTION_SCRIPT="$NEW_ROOT/root/scripts/post-extraction.sh"

# Bind-mount staging directory as /boot for the post-extraction script
mount --bind "$BOOT_STAGING" "$NEW_ROOT/boot"

if [[ -f "$POST_EXTRACTION_SCRIPT" && -x "$POST_EXTRACTION_SCRIPT" ]]; then
  log_info "Found post-extraction script in ISO, executing with ISO's logic..."
  arch-chroot "$NEW_ROOT" /bin/bash /root/scripts/post-extraction.sh "$ROOT_DEV"
  log_info "Post-extraction script completed successfully."
else
  log_error "No post-extraction script found in ISO"
  exit 1
fi

umount "$NEW_ROOT/boot"

# --- Step 9: Stage candidate boot files and create boot entry -----------------
# NOTE: We do NOT overwrite /boot or change the btrfs default here.
# The current @ and its kernel remain as automatic fallback via arch.conf.
log_progress "98" "Finalizing update..."

# Deploy new kernel to /boot/candidate/ (side-by-side with current known-good kernel)
log_info "Staging candidate boot files to /boot/candidate/..."
mkdir -p /boot/candidate
rsync -a "$BOOT_STAGING"/vmlinuz-linux /boot/candidate/
rsync -a "$BOOT_STAGING"/initramfs-linux.img /boot/candidate/
rsync -a "$BOOT_STAGING"/intel-ucode.img /boot/candidate/
sync

# Write candidate boot entry
log_info "Creating one-shot candidate boot entry..."
PARTUUID=$(blkid -s PARTUUID -o value "$ROOT_DEV")

# Kernel options shared by every FF1 boot entry (single source, ffos#126).
if [[ ! -r /root/scripts/ff1-boot-options.sh ]]; then
    echo "ERROR: /root/scripts/ff1-boot-options.sh missing; refusing to write a boot entry without the shared kernel options" >&2
    exit 1
fi
source /root/scripts/ff1-boot-options.sh
cat > /boot/loader/entries/arch-candidate.conf <<EOF
title   FF1 - Update Candidate
linux   /candidate/vmlinuz-linux
initrd  /candidate/initramfs-linux.img
initrd  /candidate/intel-ucode.img
options rootflags=subvol=@snapshots/@ota_new root=PARTUUID=$PARTUUID root_partuuid=$PARTUUID $FF1_KERNEL_OPTS
EOF

chmod 644 /boot/loader/entries/arch-candidate.conf

# Control state (feral-file#3551, F9): the candidate's .state is the snapshot
# taken at step 3, before the download, so grant approvals/revocations and
# replay-counter advances made since then would be lost on promotion. Stop
# feral-controld and mirror the live control/, control.new/ and the reset
# tombstone control.retired into the candidate here, as the last step before
# arming: everything slow or fallible (download, rsync, post-extraction, boot
# staging) is done, so controld is down only for the seconds until reboot.
# Any failure aborts before arming and the EXIT trap restarts controld. The
# same stopped window carries controld's media observation store
# (.state/media-health, ffos-user#392) best effort: a failure there is
# logged and the store is dropped, never the update.
carry_control_state "$BTRFS_TOP/@snapshots/@ota_new"

# Arming must not be cut in half by a signal: with the oneshot set but the
# script killed before it clears the restart flag, the EXIT path would
# restart controld on a device whose next boot drops its writes.
trap '' TERM INT HUP
if ! bootctl set-oneshot arch-candidate.conf; then
  log_error "Failed to arm the update candidate (bootctl set-oneshot)."
  # Clear any half-written oneshot. Only a confirmed clear makes the abort
  # path (which restarts controld) safe; if the clear fails too the
  # candidate may still be armed, so with controld stopped fall through and
  # reboot, exactly as after a successful arm. Without control state nothing
  # was stopped: abort as before.
  if bootctl set-oneshot '' || [[ "$CONTROLD_RESTART_PENDING" != 1 ]]; then
    exit 1
  fi
  log_error "Failed to clear the update candidate oneshot; rebooting with feral-controld stopped."
fi
# Armed: from here the next boot is the candidate, holding the state copied
# above. Restarting controld now (even if the reboot request below failed)
# would accept writes that boot would drop, so it stays stopped until reboot.
# Remember whether controld was stopped for this reboot: only then must the
# reboot below be forced.
CONTROLD_HELD_FOR_REBOOT=$CONTROLD_RESTART_PENDING
# shellcheck disable=SC2034 # read by restore_controld_if_stopped (sourced)
CONTROLD_RESTART_PENDING=0
# For the same reason nothing after arming may abort: an exit here would leave
# the device up with controld stopped and no reboot coming. Everything below
# is best-effort, and the reboot falls back to forced forms.
set +e
trap - ERR

log_info "Candidate boot entry created. Btrfs default unchanged."
sync

# --- Step 10: Clean up and reboot ---------------------------------------------
log_progress "99" "Cleaning up..."
log_info "Cleaning up mounts and temporary data..."
cleanup || true
trap - EXIT

log_progress "100" "Update complete! Restarting device..."
log_info "OTA update complete. Candidate boot entry created for @snapshots/@ota_new. Rebooting now..."
sync
if ! systemctl reboot; then
  # A device without control state keeps the pre-#3551 behaviour: report
  # the failure and stay up. With controld stopped the device must not stay
  # up, so force the reboot into the armed candidate.
  if [[ "$CONTROLD_HELD_FOR_REBOOT" != 1 ]]; then
    log_error "systemctl reboot failed"
    exit 1
  fi
  log_error "systemctl reboot failed; forcing the reboot into the armed candidate"
  systemctl reboot --force || reboot -f
fi
