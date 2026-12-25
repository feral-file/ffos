# Agent Notes: `feral-sys-monitord`

Scope: `components/feral-sys-monitord/**`. Root `AGENTS.md` applies here.

## Purpose

`feral-sys-monitord` is the health-signal publisher for the device: collects system resource metrics, tracks connectivity state, watches system events, publishes them over D-Bus, and serves Prometheus metrics. It observes and publishes only — recovery policy belongs in `feral-watchdog`.

## Architecture

- `main.go` wires logger, config, watchdog, connectivity, DBus, monitor, event watcher, mediator, and Prometheus server.
- `metric/` collects `SysMetrics` (`cpu`, `gpu`, `memory`, `screen`, `disk`, `uptime`, `timestamp`, and optional `dimm` and `nvme`), JSON-encoded into every `sysmetrics` D-Bus signal body.
- Temperatures come straight from `/sys/class/hwmon` by chip name (`metric/hwmon.go`) every 4 s. `dimm` and `nvme` are `{current_temperature, critical_temperature}` for the hottest module/drive with its sensor's critical limit (0 if none), omitted when there is no current reading. `feral-watchdog` holds playback on `dimm`, so a lost reading must become absent, never the last value or 0. They are excluded from the `GetSysMetrics` RPC struct, whose D-Bus signature callers depend on.
- `Connectivity` checks internet reachability by TCP-dialing in two stages under one 5 s budget: primary `8.8.8.8:443` / `8.8.4.4:443` first; fallback `223.5.5.5:443` (AliDNS) / `1.12.12.12:443` (DNSPod) only if no primary connects after 1 s or every primary fails. First success returns immediately and cancels the rest; one target's failure never cancels another. Keep the lists staged (do not merge them): the fallback covers mainland China where Google IPs are blocked without dialing Chinese endpoints from devices elsewhere.
- `SysEventWatcher` emits `gpu_hanging` and `gpu_recover` by tailing `journalctl -f -k -g amdgpu` (`classifyAMDGPUJournalLine` in `event.go`).
- `Mediator` publishes three D-Bus signals on `com.feralfile.sysmonitord` / `/com/feralfile/sysmonitord`: `sysmetrics` (JSON `SysMetrics`), `connectivity_change` (`bool`), and `sysevent` (`gpu_hanging` or `gpu_recover`).
- `dbus.go` exposes `GetConnectivityStatus(refresh bool) bool` and `GetSysMetrics() SysDBusMetrics`.
- `promserver.go` exposes Prometheus metrics at `localhost:9001`, including `gpu_temperature_celsius`, `dimm_temperature_celsius`, and `nvme_temperature_celsius` (absent without a reading). There is deliberately no "SoC is thermally limited" series: amdgpu's throttler word stayed clear while firmware held Tctl at its 90 C limit, so CPU temperature at 90 C is the signal. It also exports `net_internet_reachable` and `net_internet_probe_duration_seconds` written by `Connectivity` after generation guards for every applied probe verdict so the timeline matches D-Bus consumers.

## Amendment hazards
- Metric payloads, event names, and connectivity signals are D-Bus interface contracts for `feral-controld` and `feral-watchdog`; avoid silent renames or semantic drift.
- Sampling frequency, payload size, and publication timing affect system load and consumer correctness.

## Verification
Run in `components/feral-sys-monitord`:
- `gofmt -s -w <changed-go-files>`
- `go test ./...`
- `go vet ./...`
- `golangci-lint run --new-from-rev=HEAD~1 ./...`
