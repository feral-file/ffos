#!/bin/bash
set -euo pipefail

MAX_DAYS=7
TODAY=$(date +"%Y-%m-%d")
# Every file a unit or script appends to without its own size bound. A log
# missing here grows until the disk fills, so a new StandardOutput=append:
# target (users/feralfile/systemd-services, archiso-ff1 units) belongs here.
# The list lives in this script, not in a file on the device: a device keeps
# no copy that a later image would have to amend.
LOGS=(
  "/home/feralfile/.logs/chromium.log|/home/feralfile/.logs/backup/chromium"
  "/home/feralfile/.logs/controld.log|/home/feralfile/.logs/backup/controld"
  "/home/feralfile/.logs/sys-monitord.log|/home/feralfile/.logs/backup/sys-monitord"
  "/home/feralfile/.logs/watchdog.log|/home/feralfile/.logs/backup/watchdog"
  "/home/feralfile/.logs/vmagent.log|/home/feralfile/.logs/backup/vmagent"
  "/home/feralfile/.logs/display-restore.log|/home/feralfile/.logs/backup/display-restore"
  "/home/feralfile/.logs/log-rotation.log|/home/feralfile/.logs/backup/log-rotation"
  "/var/log/updaterd.log|/home/feralfile/.logs/backup/updaterd"
  "/var/log/auto-updaterd.log|/home/feralfile/.logs/backup/auto-updaterd"
  "/var/log/auto-recovery-updaterd.log|/home/feralfile/.logs/backup/auto-recovery-updaterd"
)

split_name() {
  local fn="$1"
  if [[ "$fn" == *.* ]]; then
    echo "${fn%.*}|.${fn##*.}"     # base|.ext
  else
    echo "$fn|"
  fi
}

rotate_log() {
  local LOG_PATH="$1" ROTATION_DIR="$2"

  [[ -z "$LOG_PATH" || "$LOG_PATH" =~ ^[[:space:]]*# ]] && return 0

  local FILENAME BASE EXT; FILENAME=$(basename "$LOG_PATH")
  IFS='|' read -r BASE EXT < <(split_name "$FILENAME")

  mkdir -p "$ROTATION_DIR"
  local ROTATED_LOG="$ROTATION_DIR/${BASE}_${TODAY}${EXT}"

  if [ -f "$LOG_PATH" ] && [ ! -f "$ROTATED_LOG" ]; then
    echo "Rotating: $LOG_PATH -> $ROTATED_LOG"
    cp --preserve=mode,timestamps "$LOG_PATH" "$ROTATED_LOG"
    truncate -s 0 "$LOG_PATH"
  else
    echo "Skip: $LOG_PATH (already exists or not found)"
  fi
  return 0
}

cleanup_old_logs() {
  local LOG_PATH="$1" ROTATION_DIR="$2"

  [[ -z "$LOG_PATH" || "$LOG_PATH" =~ ^[[:space:]]*# ]] && return 0

  local FILENAME BASE EXT; FILENAME=$(basename "$LOG_PATH")
  IFS='|' read -r BASE EXT < <(split_name "$FILENAME")

  echo "Cleaning old logs in $ROTATION_DIR for $BASE (>$MAX_DAYS days)"
  find "$ROTATION_DIR" -type f -name "${BASE}_*${EXT}" -mtime +"$MAX_DAYS" -delete
  return 0
}

main() {
  echo "Log rotation start: $(date)"
  # Root services write these; this user unit copies and truncates them.
  local root_log
  for root_log in /var/log/updaterd.log /var/log/auto-updaterd.log /var/log/auto-recovery-updaterd.log; do
    if [ -f "$root_log" ]; then sudo chown feralfile "$root_log"; fi
  done
  local entry LOG_PATH ROTATION_DIR
  for entry in "${LOGS[@]}"; do
    IFS='|' read -r LOG_PATH ROTATION_DIR <<< "$entry"
    rotate_log "$LOG_PATH" "$ROTATION_DIR"
    cleanup_old_logs "$LOG_PATH" "$ROTATION_DIR"
  done
  # The retired web player's log is no longer written or listed above, so
  # nothing else would ever prune what upgraded devices still hold, and
  # uploadLogs would keep bundling it.
  rm -rf /home/feralfile/.logs/feral-player.log /home/feralfile/.logs/backup/feral-player

  echo "Log rotation done: $(date)"
}

main
