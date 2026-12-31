# Architecture Direction

This document defines the canonical architectural boundaries and invariants for the device services in `ffos`.

## Version posture

Controller authorization is governed by [`ff1-control-v1.md`](ff1-control-v1.md) (feral-file#3551), implemented in `components/feral-controld/control` and carried with the same envelopes across the LAN hub, legacy topic relayer, and relay v2. A transport never confers or changes authority. Legacy relayer retirement follows `ff1-control-v1.md` §15.4.

- `feral-controld` is the sole owner of runtime external control (`control`, `controlgate`, `relaywire`) and in-process device setup/recovery UX.
- `feral-setupd` and `launcher-ui` no longer exist; the device services are Go end to end (with the C++ `feral-display` host on atomic KMS).

## Canonical Service Boundaries

Each service in `components/` has one responsibility and must not absorb unrelated concerns.

| Service | Responsibility | Language |
|---|---|---|
| `feral-sys-monitord` | Observe and publish device health (CPU, RAM, disk, GPU, connectivity, system events) | Go |
| `feral-watchdog` | Consume health signals and decide recovery actions (restart, clean disk, reboot, thermal/service holds) | Go |
| `feral-controld` | Relayer/LAN command routing **plus** the full device-setup domain: SoftAP provisioning, captive portal, OTA gate, on-screen setup narration, claiming, factory reset, log upload, and LAN hub | Go |
| `feral-display` | Native presentation host on atomic KMS (CEF Views for web/SVG/glTF, libmpv for standalone media), scheduling, durable playback state, overlays, and cursor routing | C++ |

Boundary rules:
- `feral-sys-monitord` is a **publisher only** — never makes recovery decisions, reboots, or calls other services.
- `feral-watchdog` is the **single owner of recovery policy** — decides kiosk restarts, disk cleanup, thermal holds, and reboots.
- `feral-controld` owns connectivity, command routing, and setup/recovery UX. Keep the setup domain (`softap`, `portal`, `provisioning`, `wifictl`, `otagate`, `setupui`) and runtime domain (`relayer`, `commandrouter`, `devicectl`, `playercontrol`, `playerlink`, `hub`) legible; never leak watchdog recovery policy here.
  - Because `feral-controld` is the device's sole provisioning path, its unit sets `StartLimitIntervalSec=0` (`Restart=always`, `RestartSec=5`) and `main.go` brings up the LAN hub, mDNS, and provisioning **before** relayer init and player-link wiring (relayer connect is best-effort, never fatal).
- **Kiosk vs. daemon ownership:** daemons own state, policy, and side effects; `feral-display` renders what it is told over its private Unix socket (`playerlink`). `users/feralfile/scripts/start-kiosk.sh` (unit name `chromium-kiosk.service`) is a one-shot launcher that never gates on the network and never restarts the host itself.

## Deliberately-open LAN surface (release-scoped, pending security sign-off)

This release ships three LAN-facing surfaces open wholly or in part without authentication. They are accepted, release-scoped decisions named here for security sign-off:

1. **Command API on `:1111`, open to the device's own network for what can be undone.** `POST /api/cast` routes through `hub/middleware.go` (the single cross-route chokepoint), whose first check is the **local-source rule** (`hub/localsource.go`, feral-file#3551): any source outside loopback, RFC 1918, `169.254/16`, `fe80::/10`, `fc00::/7`, CGNAT `100.64/10` (Tailscale, restricted by `feral_owner`), or an on-link interface prefix is refused `403 lan_only` on every route (envelopes and WebSocket included).
   - **Control protocol fail-closed activation:** `control.enabled` starts the protocol on devices without control state; any device with `.state/control/` or `.state/control.retired` runs the protocol regardless of `controld.json` (which full-image OTAs replace). Corrupt control state enters `locked` (never silently unowned). Factory reset writes `.state/control.retired` before deleting `.state/control/` so a rolled-back reset stays locked.
   - **LAN-open rule ([`ff1-control-v1.md`](ff1-control-v1.md) §7.2):** controller-tier commands (anything the next command can undo) are admitted in plaintext from local sources in `legacy` (plus `showPairingQRCode`) and in `enrolled` while the owner's LAN switch (`setLanControl`, `.state/control/lan.json`, default open, fail-closed on damage) is open; closed, the LAN refuses all plaintext (`403 enrollment_required`). Owner-tier commands (`sshAccess`, `factoryReset`, `startWifiSetup`, `updateToLatestVersion`, `shutdown`, owner settings) always require an owner envelope. Owned devices close `/api/screenshot` and withhold `topic_id` on every LAN payload (`getDeviceStatus`, `/api/notification`, `/metrics`, mDNS).
   - **Pairing & residuals:** first owner enrolls via physical sight of the screen's single-use claim QR (§5.1); additional controllers use owner-initiated registration (§5.6). Residuals: anyone on the LAN can run controller-tier commands while the owner's LAN switch is open (close on shared networks); DDC power off (VCP D6) cannot be undone over DDC on some panels; captive portal carries its own residual (`ff1-control-v1.md` §13).
2. **Prometheus `/metrics` on the LAN.** Served unauthenticated on `:1111/metrics` on the same local-source surface.
3. **System-wide unprivileged-port floor.** Because `feral-controld` runs as `systemd --user` (uid 1000) where `CAP_NET_BIND_SERVICE` is inert, the base image sets `net.ipv4.ip_unprivileged_port_start=80` (`archiso-ff1/airootfs/etc/sysctl.d/10-unprivileged-port-start.conf`) so the captive portal can bind `:80`. This applies to every process on the device.

Deployments treat the LAN as a trust boundary for the open command set (until closed), `/metrics`, and an ownerless device. See [`docs/api-design.md`](api-design.md) for wire surfaces and the `contract` dual-running field.

## Cross-Service Communication Contracts

- **D-Bus (session bus, user scope):** one-way signals from `feral-sys-monitord` (`sysmetrics`, `connectivity_change`, `sysevent`) to `feral-controld` and `feral-watchdog`; RPCs `GetConnectivityStatus` and `GetSysMetrics` on `feral-sys-monitord`. `feral-controld` exports no RPCs and emits no signals. Full registry in [`docs/api-design.md`](api-design.md).
- **WebSocket relayers:** `feral-controld` alone connects remotely. Relay v2 (`relayV2.endpoint`, [`ff1-control-v1.md`](ff1-control-v1.md) §10) holds two independent sockets (keyed `thumb(devSig)` and device-ID channel) whenever control authority runs. Legacy `relayer.endpoint` is optional and omitted from 3.0.0+ images (§15.4); when configured, permanent dial errors latch `ErrLegacyRetired` (escalating 1m→1h probe + once per online edge) instead of exiting.
- **Native player IPC (`playerlink`):** `feral-controld` (playback, overlays, setup narration) and `feral-watchdog` (health probes) speak the versioned, bounded Unix socket protocol in [`components/feral-display/protocol/README.md`](../components/feral-display/protocol/README.md) and [`playback-plan.md`](../components/feral-display/protocol/playback-plan.md). Normal playback opens no DevTools port; the only product DevTools client is `offlinecache`'s isolated capture Chromium (`:9223`).
- **LAN hub (`:1111`), mDNS (`_ff1._tcp`), SoftAP + captive portal (`:80`), DDC/CI (`ddcutil`):** wire surfaces and protocols live in [`docs/api-design.md`](api-design.md). Screenshots capture active Cage output via `grim` apart from the player command link (compositor observation, not HDMI/panel proof). DDC/CI supports brightness, contrast, volume, and power (no mute — VCP `0x8D` is a different function on the Toko board).

## Persistence and State Ownership

Each service owns its state files exclusively. No two services read/write another's state file.

| Owner | Path | Contents |
|---|---|---|
| `feral-controld` | `/home/feralfile/.state/control/` | Control identity, grants, replay counters, `lan.json` (carried across OTA by `ota-control-state.sh`) |
| `feral-controld` | `/home/feralfile/.state/control.retired` | Factory-reset tombstone keeping a rolled-back reset locked |
| `feral-controld` | `/home/feralfile/.state/controld.state` | Legacy relayer topic ID, connected device (ID, name, platform) |
| `feral-controld` | `/home/feralfile/.state/screen-orientation` | Last committed screen orientation |
| `feral-controld` | `/home/feralfile/.state/display-at-playlist.json` | Refreshable source identity for active `displayAt` request |
| `feral-controld` | `/home/feralfile/.state/analytics-toggle-off` | Presence = analytics disabled |
| `feral-controld` | `/home/feralfile/.state/beta-features-toggle-on` | Presence = beta features enabled |
| `feral-controld` | `/home/feralfile/.state/saved-volume` | Persisted volume level |
| `feral-controld` | `/home/feralfile/.state/device-name.json` | Owner-set display label (read failure degrades to serial; cleared on factory reset) |
| `feral-controld` | `/home/feralfile/.state/media-health/store.db` | Permanent bbolt media observation store (best-effort OTA carry; cleared on factory reset) |
| `feral-controld` | `/home/feralfile/.cache/offline-artworks/` | Content-addressed offline cache + device-local onchfs/web3/ipfs store (512 MiB cap when offline cache is off) |
| `feral-controld` | `/home/feralfile/.ssh/authorized_keys` | Managed on behalf of `sshAccess` |
| updater scripts | `/home/feralfile/ff1-config.json` | Device branch, version, commit, update channel URLs (read-only at runtime) |
| system | `/etc/hostname` | Device serial/identity (read-only at runtime; mDNS id, SoftAP SSID, device ID) |
| `feral-watchdog` | `/home/feralfile/.state/failed_recovery_version` | Recovery candidate version that failed to boot |
| `feral-watchdog` | `/home/feralfile/.state/watchdog-chromium-fallback.json` | Consecutive fallback-hold reboot count across boots (ffos-user#254; deleted on healthy probe; unreadable = 0) |

Rules:
- State writes must be atomic (`FILE.tmp` → `FILE`), human-readable JSON/text where applicable, and forward-compatible (additive fields only without coordinated migration).
- State is not a message bus — cross-service reactions use D-Bus signals, not file polling.
- Btrfs snapshot rotation and factory-reset rollback mechanics live in [`docs/SNAPSHOT_SYSTEM_V2_FLOW.md`](SNAPSHOT_SYSTEM_V2_FLOW.md) and [`docs/DEVICE_LIFECYCLE.md`](DEVICE_LIFECYCLE.md); the in-process `resetStaged` latch contract lives in [`components/feral-controld/AGENTS.md`](../components/feral-controld/AGENTS.md).
- Package versions are `0.<input hash>` (`scripts/package-set.py`); all components in an image ship from one commit.

## Current-v1 invariants agents must not break

These invariants apply while v1 compatibility gates remain active; retiring a transport follows `ff1-control-v1.md` §15.

1. `feral-sys-monitord` emits signals; it never takes recovery actions or calls other services.
2. `feral-watchdog` consumes signals; it never emits its own D-Bus health signals.
3. `feral-controld` is the only service that connects to the remote relayer.
4. `playerlink` is used by `feral-controld` (playback, overlays, setup narration) and `feral-watchdog` (health). Normal playback opens no DevTools port; the only product DevTools endpoint is `offlinecache`'s capture Chromium (`:9223`), driven by `feral-controld` alone.
5. Provisioning has one owner (`feral-controld`, via SoftAP + captive portal). There is no BLE/GATT surface and no second provisioning path.
6. State files under `/home/feralfile/.state/` are single-owner. No two services write the same file.
7. The kiosk (`feral-display` on atomic KMS) is launched by `start-kiosk.sh`; it does not restart the host after a crash — `feral-watchdog` or systemd does.
8. The LAN hub listener (`:1111`) binds unconditionally when `enableHub` is on (default on) and must not be re-gated on internet or relayer state. mDNS discoverability, by contrast, is link-keyed.
9. `feral-controld` startup brings up the hub, mDNS, and provisioning before relayer init and player-link wiring, and relayer connect is never fatal.
10. `feral-sys-monitord` exposes D-Bus RPCs (`GetConnectivityStatus`, `GetSysMetrics`) relied on by `feral-controld`. Do not remove without a coordinated update to all callers.
11. The `:1111` LAN-open command set (controller tier, local sources only, while the owner's switch is open), `:1111/metrics`, and `ip_unprivileged_port_start=80` are release-scoped surfaces ("Deliberately-open LAN surface" above). A command joins the controller tier only if the next command can undo it. Add LAN authorization at `hub/middleware.go` or in `control/policy.go` (§7.2), never by diverging routes.
12. `feral-controld` must never call `systemctl restart`/`reboot` on the player's behalf or decide process recovery. `feral-watchdog` remains the sole owner of escalation, restart/fallback-hold/reboot-cap ladders, and suppression gates.
