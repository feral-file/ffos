# Feral Watchdog

The Feral Watchdog daemon monitors system health and takes corrective actions when issues are detected.

## Native player health and recovery

The watchdog probes the native host's private Unix socket every 5 seconds, using version negotiation and `health.get`. It validates socket ownership, peer UID, bounded frames, correlation, and host identity. A renderer failure is not a host failure: the C++ host owns three bounded renderer retries and keeps its command interface and error UI alive. No CDP connection or `/json/version` is used. Legacy metric/type names and the `chromium-kiosk.service` unit name are retained for operational continuity.

Recovery ladder:
- **Startup / post-restart grace:** 90 seconds before first connection or after a restart.
- **Unhealthy threshold:** 20 seconds of consecutive probe failures after a successful probe.
- **Restart cap:** at most 3 kiosk restarts within 5 minutes, then a 15-minute Plymouth fallback screen hold (`feral-kiosk-fallback.service`).
- **Cross-boot reboot cap:** 1 fallback reboot is allowed across boots before parking on the fallback screen (state cleared on the first healthy native probe).

Suppression gates:
- Headless (DRM counts only `connected`, failing open when unreadable), developer VT, active update, and already-activating `chromium-kiosk.service` gates all suppress escalation. Returning from a gate re-arms the 90 s startup grace.
- **Active update gate (`update_gate.go`):** reads `/proc/locks` (never takes the lock) for a held flock on `/run/feral-updater.lock`. Holds are capped at **8 hours** per updater PID; past the ceiling the gate fails open with an error log.
- Watchdog alone owns process escalation; `feral-controld` never restarts the player to repair a command connection.

## Thermal protection

Watchdog sends a level-triggered `health.set {thermal:true}` while either part requires a hold, releasing artwork backends without replacing the playlist. Reaffirming the level covers a host restart during heat.

- **DIMM (memory module):** triggers after 10 s at or above the critical temperature reported by its sensor (85 °C on modules seen so far); clears 10 °C below that limit. The module has no self-limiter and the fan follows CPU temp, so GPU-heavy artwork can overheat it while CPU stays cool (`docs/evidence/factory-aging-thermal-20261209`). Without a reading or critical limit from `feral-sys-monitord`, no hold fires.
- **CPU:** triggers after 10 s at or above 93 °C; clears below 88 °C (fallback for SoC firmware that does not regulate at 90 °C).

## Systemd service monitoring

Reports `health.set {serviceFailure:true}` for `chromium-kiosk.service`, `feral-controld`, and `feral-sys-monitord` failures; clearing it does not navigate or reset playback. The intentional `feral-controld` OTA-stop exemption remains tied to both the marker and the updater lock.

## Resource monitoring (GPU, DISK, RAM)

All reboots pass through `rebootSystem`, which defers reboots with a rate-limited warning while the `/run/feral-updater.lock` update gate is active.

### GPU

On `gpu_hanging`, schedules a reboot after **15 seconds**. If `gpu_recover` arrives before the timer fires, the reboot is cancelled and the kiosk is restarted (unless the fallback screen is up). The scheduled reboot is one-shot and is dropped if it fires mid-update.

### DISK

Evaluated on incoming `sysmetrics` signals; sits out active updates entirely (neither `pacman -Scc` nor reboot runs while the update gate is held, resuming once released).

- Usage > 90% (or > 95% before cleanup): runs `pacman -Scc --noconfirm`, marks cleaned, and enters a 10 s cooldown.
- After cooldown:
  - > 95% (already cleaned): reboot (`disk_full`).
  - > 90%: clean again.
  - ≤ 90%: normal, reset cleaned state.

### RAM

No rule. `feral-watchdog` does not act on memory metrics; the kernel OOM-kills an artwork that exceeds available memory (ffos#288). High utilization alone is not a fault: a heavy work can run at 96% for hours, and restarting it only reloads it.

## Vmagent integration

### Configuration

Configure in `/home/feralfile/.config/watchdog.json` (`vmagent.url` is optional and defaults to `http://0.0.0.0:9431/api/v1/import/prometheus`):

```json
{
  "vmagent": {
    "url": "http://0.0.0.0:9431/api/v1/import/prometheus"
  }
}
```

The player socket defaults to `$XDG_RUNTIME_DIR/ff-player/player.sock` (`FF_PLAYER_SOCKET` overrides it for isolated tests). Legacy `cdp.endpoint` config is ignored.

### Metrics sent

- `ff_crash_reboot{reason="<reason>"} 1` — `reason` ∈ `chromium_crash`, `gpu_hang`, `disk_full`
- `ff_chromium_fallback_parked{consecutive_reboots="<n>"} 1`
- `ff_service_failed{service="<service>"} 1`
- `service_failed_incident 1`
