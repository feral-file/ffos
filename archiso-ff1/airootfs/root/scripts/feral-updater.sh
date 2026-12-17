#!/bin/bash
set -euo pipefail

LOCKFILE="/run/feral-updater.lock"

log_info() {
  local message="$1"
  echo "$(date '+%Y-%m-%dT%H:%M:%S%z') [INFO] id=$UNIQUE_ID message=\"$message\""
}

log_error() {
  local message="$1"
  echo "$(date '+%Y-%m-%dT%H:%M:%S%z') [ERROR] id=$UNIQUE_ID message=\"$message\""
}

AUTO_MODE="false"
if [[ "${1:-}" == "--auto" ]]; then
  AUTO_MODE="true"
  shift
fi

IMAGE_OVERRIDE=""
if [[ "${1:-}" == "--image" ]]; then
  # An explicit URL must select one object, with no curl URL globbing.
  url_glob='[][{}]'
  if [[ $# -lt 2 || $# -gt 3 || ! "${2:-}" =~ ^https://[^/?#[:space:]]+/[^?#[:space:]]+\.iso$ ||
        "${2:-}" =~ $url_glob ]]; then
    echo "Usage: $0 [--auto] [--image https://host/path/image.iso] [update-id]" >&2
    exit 1
  fi
  IMAGE_OVERRIDE="$2"
  shift 2
fi

# Accept UNIQUE_ID from argument, or default to current UNIX timestamp
if [[ $# -ge 1 && -n "$1" ]]; then
  UNIQUE_ID="$1"
else
  UNIQUE_ID="$(date +%s)"
fi

# Respect the owner's automatic-updates setting (feral-file#3657).
# Only timer-driven (--auto) runs check this flag; manual updateToLatestVersion
# (feral-updater-run@.service) and --image runs always proceed.
AUTO_UPDATE_STATE_FILE="/home/feralfile/.state/auto-update"
if [[ "$AUTO_MODE" == "true" && -z "$IMAGE_OVERRIDE" && -r "$AUTO_UPDATE_STATE_FILE" ]]; then
  auto_setting="$(tr -d '[:space:]' < "$AUTO_UPDATE_STATE_FILE" 2>/dev/null || true)"
  if [[ "$auto_setting" == "false" ]]; then
    log_info "Automatic updates are disabled ($AUTO_UPDATE_STATE_FILE); skipping update."
    exit 0
  fi
fi

# Acquire exclusive lock (non-blocking).
#
# Contract with feral-watchdog (ffos#124): components/feral-watchdog/
# update_gate.go reads this lock from /proc/locks and makes the watchdog
# defer its reboots and Chromium escalation while it is
# held, so an update is not killed by recovery actions it provokes itself.
# That relies on this path and on the lock staying held across the image
# update below until it has requested its reboot (it gets 9>&- only so it
# does not inherit the fd; this shell keeps it). Moving the lock or releasing it
# early silently turns the watchdog's gate off. The watchdog caps one hold at
# 8 h, so a wedged update cannot disable recovery indefinitely.
exec 9>"$LOCKFILE"
if ! flock -n 9; then
  log_error "Lock already held by another instance."
  [[ -z "$IMAGE_OVERRIDE" ]] || exit 1
  exit 0
fi

# Release lock and clean up on any exit (success, error, or signal)
cleanup() {
  flock -u 9 2>/dev/null || true
}
trap 'code=$?; log_error "EXCEPTION ERR: LINE=$LINENO CMD=\"$BASH_COMMAND\""; exit $code' ERR
trap cleanup EXIT

# Terminate recovery update if it's running to avoid conflicts
if systemctl is-active --quiet feral-recovery-update.service; then
  log_info "Recovery update service is running. Stopping it to proceed with normal OTA update..."
  systemctl stop feral-recovery-update.service || log_error "Failed to stop recovery update service"
  # Wait a moment for cleanup
  sleep 2
fi

# internet_reachable: TCP 443 to Google, then to mainland-China resolvers.
source /root/scripts/internet-check.sh
if ! internet_reachable; then
  log_error "No network connection. Aborting update."
  [[ -z "$IMAGE_OVERRIDE" ]] || exit 1
  exit 0
fi

if [[ -n "$IMAGE_OVERRIDE" ]]; then
  log_info "Running full OTA update with the explicitly selected image."
  /root/scripts/feral-system-update.sh "$IMAGE_OVERRIDE" "$UNIQUE_ID" 9>&-
  exit 0
fi

ENV_MODE="test"
if [[ -r /home/feralfile/.state/environment ]]; then
  ENV_MODE="$(cat /home/feralfile/.state/environment 2>/dev/null | xargs)"
fi

if [[ "$ENV_MODE" == "live" ]]; then
  CONFIG_FILE="/home/feralfile/ff1-config.json"
  VMAGENT_IMPORT_API="http://0.0.0.0:9431/api/v1/import/prometheus"

  log_info "📖 Reading config from $CONFIG_FILE"
  branch=$(jq -r '.branch' "$CONFIG_FILE")
  current_version=$(jq -r '.version' "$CONFIG_FILE")
  ENDPOINT=$(jq -r '.endpoint' "$CONFIG_FILE")

  API_URL="$ENDPOINT/api/latest/$branch"
  log_info "🌐 Fetching latest version info from: $API_URL"
  response=$(curl -s -f -L "$API_URL")
  latest_version=$(jq -r '.latest_version' <<< "$response")
  min_upgradeable_version=$(jq -r '.min_upgradeable_version' <<< "$response")
  image_url=$(jq -r '.image_url' <<< "$response")

  log_info "🆚 Current: $current_version  →  Remote: $latest_version"
  log_info "Minimum upgradeable version: $min_upgradeable_version"

  # if current version is less than min upgradeable version, exit with log warning
  if ! printf '%s\n%s\n' "$min_upgradeable_version" "$current_version" | sort -V -C; then
    log_info "Current version $current_version is less than minimum upgradeable version $min_upgradeable_version. Aborting update."
    exit 0
  fi
  
  if [[ "$latest_version" != "$current_version" ]]; then
    # Send start event to vagent
    if curl -sS --max-time 5 "$VMAGENT_IMPORT_API" -o /dev/null; then
      log_info "VMAGENT reachable at $VMAGENT_IMPORT_API"
      METRIC="ff_ota_update{event=\"start\",target_version=\"$latest_version\"} 1"
      if curl -sS -X POST "$VMAGENT_IMPORT_API" --data-binary "$METRIC" -w "%{http_code}" | grep -q "204"; then
        log_info "Successfully sent OTA update notification to $VMAGENT_IMPORT_API"
      else
        log_error "Failed to send OTA update notification to $VMAGENT_IMPORT_API"
      fi
    else
      log_error "VMAGENT not reachable at $VMAGENT_IMPORT_API, not pushing OTA update notification."
    fi
    log_info "📦 New Image version detected. Running full OTA update..."
    /root/scripts/feral-system-update.sh "$image_url" "$UNIQUE_ID" 9>&-
  else
    # Nothing else to do: daemons and the player reach a device only inside
    # a full image, so units, session scripts and binaries always match.
    # The progress=100 line is the completion signal: feral-controld's OTA
    # gate (feral-controld otagate/runner.go) ends a run only on that or on an
    # [ERROR] line, and reports a run that exits without one as failed.
    echo "$(date '+%Y-%m-%dT%H:%M:%S%z') [PROGRESS] id=$UNIQUE_ID progress=100 message=\"Image already up-to-date.\""
  fi
else
  log_info "Aborting update in test mode. No updates will be applied."
fi
