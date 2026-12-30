# Agent Notes: `feral-sys-monitord`

Scope: `components/feral-sys-monitord/**` (root `AGENTS.md` also applies).

## Purpose & boundary

`feral-sys-monitord` is the **observation and publication** daemon for device health (metrics, connectivity, kernel GPU events, Prometheus). It is a publisher only — never add reboot, restart, or recovery policy here (that belongs in `feral-watchdog`).

## Contracts & amendment hazards

- **D-Bus interface (`com.feralfile.sysmonitord` / `/com/feralfile/sysmonitord`):**
  - Signals: `sysmetrics` (JSON-encoded `SysMetrics` `[]byte`), `connectivity_change` (`bool`), `sysevent` (`gpu_hanging` or `gpu_recover` string, from tailing `journalctl -f -k -g amdgpu` in `event.go`).
  - RPCs: `GetConnectivityStatus(refresh bool) bool`, `GetSysMetrics() SysDBusMetrics`.
  - Treat names, payload shapes, and sampling cadence as cross-daemon contracts with `feral-controld` and `feral-watchdog`.
- **`dimm` and `nvme` temperature invariant (`metric/hwmon.go`):** read every 4 s from `/sys/class/hwmon` by chip name as `{current_temperature, critical_temperature}` (hottest module/drive; critical limit from sensor, 0 if none). **Omit from `SysMetrics` and Prometheus while there is no current reading** — `feral-watchdog` holds playback on `dimm`, so a lost reading must become absent, never a stale value or `0`. Keep both out of the `GetSysMetrics` RPC struct, whose D-Bus signature callers depend on.
- **Staged connectivity fallback (`connectivity.go`):** TCP-dial in two stages under one 5 s budget: primary `8.8.8.8:443` / `8.8.4.4:443` first; fallback `223.5.5.5:443` (AliDNS) / `1.12.12.12:443` (DNSPod) only if no primary connects within 1 s or all primaries fail. First success cancels the rest; one failure never cancels another. The fallback handles mainland-China networks where Google is blocked (feral-file#3539), staged so non-mainland devices do not dial Chinese infrastructure on every probe — **do not merge the two lists**.
- **Prometheus (`localhost:9001`, `promserver.go`):**
  - Exposes CPU gauges, `gpu_temperature_celsius`, `dimm_temperature_celsius`, `nvme_temperature_celsius` (absent without a reading), and `net_internet_reachable` / `net_internet_probe_duration_seconds`.
  - **No thermal-throttler series:** amdgpu's `gpu_metrics` throttler word stayed clear while firmware held Tctl at its 90 °C limit on bench hardware (`docs/evidence/factory-aging-thermal-20261209`), so CPU temperature at 90 °C is the real signal.
  - Write `net_internet_*` gauges only after generation guards for **applied** verdicts so Prometheus never disagrees with what D-Bus consumers received.

## Verification

```sh
gofmt -s -w <changed-go-files>
go test ./...
go vet ./...
golangci-lint run --new-from-rev=HEAD~1 ./...
```
