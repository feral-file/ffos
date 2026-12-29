# API and Protocol Direction

This document defines the canonical API and protocol contracts for the device services in `ffos`.

## FF1 log streaming

`feral-controld` mirrors its emitted zap records to the public FF1 Cloudflare Pipeline Stream (`ff-logging`). Records use service `feral-controld` and the hostname-backed FF1 device ID. `logStreaming.sampleRate` configures `feral-controld`, while `logStreaming.playerSampleRate` independently configures `player` sessions; each is evaluated once per session, defaults to `1` when absent, and uses `0` to disable remote delivery.

A log session ends after 5 seconds idle or 1 minute continuous, whichever comes first; every record carries `context.session_id`. Routine heartbeat, ping/pong, and unchanged status-poll messages must not be logged so independent sessions are not bridged.

The public stream receives only the stable log message, logger name, device ID, and session context — never arbitrary zap fields (which can hold signed URLs, Wi-Fi identifiers, MAC addresses, or command payloads). Message sanitization strips URL credentials/query strings and recognizable credential assignments before upload.

Player records (service `player`) come from `playerlog` tailing `~/.logs/chromium.log`: each recognized line emits a fixed component label (`media`, `cef.content`, `compositor`, `artwork.console`, …) and mapped `level`. Raw line text never leaves the device, since it can contain artwork URLs and console output.

---

## Version posture

The registries and wire shapes below document the deployed interfaces. Controller authorization is governed by [`ff1-control-v1.md`](ff1-control-v1.md) (feral-file#3551): an `ff1Envelope` carries signed/encrypted requests across the LAN hub, legacy topic relayer, and relay v2 alike, and the per-state plaintext policy (§7.2) decides what each route admits without one. `feral-controld` owns runtime external control and in-process setup/recovery UX ([`architecture.md`](architecture.md)). mDNS is discovery only, never proof of identity or authority.

A paired website using a display grant can send sealed `getDeviceStatus` with `req: {}` in the signed claims over relay v2; its sealed reply contains only `res: {"screenRotation":"portrait"}` (`landscape` | `portrait` | `landscapeReverse` | `portraitReverse`). See [display-grant authorization rules](ff1-control-v1.md#57-display-grants).

---

## D-Bus Naming and Versioning Conventions

### Bus name pattern

```
com.feralfile.<service>
```

Examples: `com.feralfile.controld`, `com.feralfile.sysmonitord`, `com.feralfile.watchdog`.

### Object path pattern

```
/com/feralfile/<service>
```

Examples: `/com/feralfile/controld`, `/com/feralfile/sysmonitord`.

### Interface pattern

```
com.feralfile.<service>
com.feralfile.<service>.<category>
```

Example: `com.feralfile.controld.general`.

### Versioning

There is currently no version suffix in any D-Bus name. Use a version suffix (e.g. `com.feralfile.controld.v2`) if a breaking change is unavoidable, keeping the old interface active until all callers update together.

### Complete interface registry

| Bus name | Object path | Interface | Type | Members |
|---|---|---|---|---|
| `com.feralfile.controld` | — | — | Bus name only (no exported RPCs or signals) | — |
| `com.feralfile.sysmonitord` | `/com/feralfile/sysmonitord` | `com.feralfile.sysmonitord` | RPC | `GetConnectivityStatus(refresh bool) → (bool, error)`, `GetSysMetrics() → (*SysDBusMetrics, error)` |
| `com.feralfile.sysmonitord` | `/com/feralfile/sysmonitord` | `com.feralfile.sysmonitord` | Signal emitter | `sysmetrics`, `connectivity_change`, `sysevent` |
| `com.feralfile.watchdog` | — | — | Bus name only (no exported RPCs or signals) | — |

Setup/recovery handlers (`showPairingQRCode`, `factoryReset`, `updateToLatestVersion`, `uploadLogs`) are in-process inside `feral-controld`; `feral-controld` exports no RPCs and emits no signals. Under `architecture.md` invariant 12, `feral-controld` must never restart `chromium-kiosk.service` or reboot.

---

## Request and Response Schema Rules

### D-Bus RPC

- Methods return typed Go values plus `*dbus.Error` (`nil` = success; non-nil = human-readable error message).
- Callers must retry, fall back, or log errors — never silently ignore.
- Control flags (e.g. `refresh bool` on `GetConnectivityStatus`) are explicit positional args, not map entries.

### D-Bus Signals

Signals carry either a single primitive (`connectivity_change`: `bool`) or a JSON-serialized `[]byte` for structured payloads (`sysmetrics`).

A daemon matching the `/com/feralfile` path namespace receives its own emitted signals (godbus compares unique sender name against the well-known name from `NameAcquired`, which never matches); signal handlers must drop payloads on their own object path before logging or dispatching.

Do not alter signal payload shapes without updating all consumers; prefer additive JSON fields.

### Current-v1 relayer WebSocket protocol

All messages are JSON.

**Inbound (device receives from relayer):**
```json
{
  "messageID": "system" | "<arbitrary-id>",
  "message": {
    "command": "<command-type>",
    "request": { "<key>": <value> }
  }
}
```

- `messageID == "system"`: saves `message.topicID` to state; on the first empty → non-empty assignment, triggers the auto-claim observer.
- Any other `messageID`: command message routed to `commandrouter`.

**Outbound (device sends to relayer):**
```json
{
  "type": "<response-type>",
  "messageID": "<echoed-from-request>",
  "message": <any>
}
```

**Relayer reconnect & keepalive:**
- Transient network errors retry with randomized 1–5 s backoff; server-busy (429/5xx/refused) and unclassified errors use 10–60 s (unclassified stops after 11 attempts); permanent errors stop immediately (and latch `ErrLegacyRetired` on legacy relayer).
- `controld` sends both WebSocket `Ping` frames and `{"type":"ping"}`; either `Pong` frame or `{"type":"pong"}` keeps the session alive. `pong` is consumed internally and never dispatched to `commandrouter`.

**Command routing (`commandrouter`):**
- `Command.DeviceCtlCommand()` → `devicectl` executor.
- Mint pairing (`getMintPairingSession`, `startMintPairingSession`, `joinMintPairingChannel`, `closeMintPairingSession`, `mintPairingApprovalDecision`) → `mintpairing` (controld-owned; never exposes browser tokens to the player).
- Offline caching (`downloadPlaylistItem`, `downloadPlaylist`, `clearPlaylistItemCache`, `clearPlaylistCache`, `getOfflineCacheStatus`) → `offlinecache` (full contract in [`controld-inbound-controller-messages.md`](controld-inbound-controller-messages.md)).
- Otherwise → `playercontrol.Native` typed Unix-socket operation (`components/feral-display/protocol/README.md`); unsupported operations fail explicitly.
- On `checkStatus` replies, noncanonical `deviceSettings.showingKey` values (non-UUID strings that may hold signed URLs) are stripped before both LAN and relayer responses.

**Device-control relayer commands (`devicectl`):**

| Command | Request fields | Notes |
|---|---|---|
| `dragGesture` | `cursorOffsets` | Array of `{dx, dy}` step deltas. |
| `tapGesture` | `button` | `left` (default), `right`, or `middle`. |
| `doubleTapGesture` | `button` | Same button selection as `tapGesture`. |
| `longPressGesture` | `button` | Same button selection as `tapGesture`. |
| `clickAndDragGesture` | `cursorOffsets` | Press and move; button stays held across consecutive batches and releases 600 ms after the last batch or immediately on another gesture/error. Capped at 16 offsets per batch. |
| `zoomGesture` | `scaleSteps` | Positive float scale factors dispatched as non-Ctrl `mouseWheel` at current cursor anchor (no browser zoom). |
| `setSleepSchedule` | `enabled`, optional `sleepTime`, `wakeTime` (`HH:MM`), optional `days` | Persists sleep/wake window and active weekdays. |
| `sleepNow` / `wakeNow` | — | Manual override toward sleep/awake until next schedule boundary. |
| `setDeviceName` | `name` (required, non-null string) | Sets display label; `""` clears back to serial. |
| `ddcPanelControl` / `ddcPanelStatus` | JSON action / empty | DDC/CI brightness, contrast, volume, power via `ddcutil` (no mute; VCP `0x8D` is a different function on Toko boards; field shapes in `devicectl/ddc.go`). |

**Device name contract:** `setDeviceName` stores an owner-chosen label in `/home/feralfile/.state/device-name.json`. It is a display label, never identity (hostname remains the serial and mDNS TXT `id`). `name` is required and non-null (`{}`, `null`, `{"name":null}` are rejected); `""` clears it. Normalization: control chars → space, formatting/bidi/zero-width/BOM/line-sep removed, whitespace collapsed, truncated to **32 runes** with no ellipsis. Responses, mDNS TXT `name`, and `device_status.message.deviceName` carry the stored form. `device_status.message.deviceName` is always present on supporting firmware (`""` when unnamed), serving as the capability gate. mDNS re-registers on change; the DNS-SD instance label falls back to serial (or literal `FF1` if the serial has metacharacters) when the name exceeds 63 octets or contains `.` or `\` (RFC 6763 §4.3; zeroconf does no escaping). Serialized with factory reset, which clears the record.

**Sleep schedule vs. FFP panel power contract:** `setSleepSchedule`, `sleepNow`, and `wakeNow` apply FF1 player sleep (`playback.sleep`) synchronously before returning success; DDC panel power aligns asynchronously on a coalescing worker (best-effort; not waited on at process exit). `sleepSchedule` in replies and `device_status.message.sleepSchedule` reflects player sleep intent and may temporarily disagree with `ddcPanelStatus`.

**Display requests while asleep contract:** a controller-originated `displayPlaylist` or `displayDefaultPlaylist` while asleep applies `wakeNow` first (failing the request if wake fails); device-originated pushes (refreshes, `displayAt` boundaries) do not wake a sleeping player.

**Sleep schedule active days contract:** `days` accepts lowercase 3-letter tokens (`sun`–`sat`; case/whitespace-insensitive, deduplicated, canonicalized Sunday-first). Unselected days sleep for the entire civil day. Omitted/`null` preserves stored days; `[]` is rejected; all 7 days normalizes to omitted (wire-compatible with pre-days firmware). Manual `sleepNow`/`wakeNow` overrides are day-blind and expire at the next opposite clock boundary.

Successful `setSleepSchedule`/`sleepNow`/`wakeNow` responses return `{"ok": true, "sleepSchedule": {enabled, sleepTime, wakeTime, days?, currentState: "awake"|"sleeping", overrideState?, overrideUntil?, nextTransitionAt?}}` (same shape in `device_status.message.sleepSchedule` when readable).

**Other controld-owned commands:**
- `runNetworkDiagnostics`: runs the observe-only netlog diagnosis ladder synchronously (worst-case ~16 s, 25 s backstop inside hub's 30 s write deadline; disruptive storm tier, deduped in-flight). Field reference in [`controld-inbound-controller-messages.md`](controld-inbound-controller-messages.md).
- `uploadLogs`: accepts `userId`, `apiKey`, `title`, and optional `supportBundleID`/`support_bundle_id` (camelCase wins). ACKs immediately and runs in-process (single-flight, 10-minute budget, v2 pre-sign POST + S3 `application/zip` PUT; `userId`/`title` validated for parity only).
- `startMintPairingSession`: creates/reuses one Mint Pairing Broker channel and displays the short code via `mintPairingDisplay` (`overlay.set`). Returns `{ok, status, channelID, pairingCode, expiresAt}` (`already_started` if active) or `{ok:false, error:{code}}`. Terminal states hide the overlay; raw browser session tokens are never exposed.
- `mintPairingApprovalDecision`: returns `{ok, status|error.code, approvalRequestID?}`. Optional `keepPaired: true` requests `persistent: true` (no `expiresInSeconds`) from `ff-relayer` only when the requester declared `supportsPersistentSessions`; otherwise mints an 86,400 s timed session reported as `lifetime: "timed_fallback_requester"`. Delivered persistence/expiry follows the relayer's response (`persistent: true`, `expiresAt: null` if honored; timed otherwise). Without `keepPaired`, TTL defaults to 3,600 s (floor 90 s, cap 86,400 s). Raw browser session tokens and DP-1 playlists never appear in this command or mint-pairing notifications.

**Outbound notifications (`feral-controld`):** pushed over relayer WebSocket and local hub clients with `{notification_type, message}` (mint-pairing approval notifications are relayer-only):

- `player_status` — playback/UI state from native player snapshot (`checkStatus`; composition fields in `components/feral-controld/status/status.go`). Controld-owned fields override/strip any player-supplied copy:
  - `renderStatus`: numeric authoritative artwork outcome (`0` pending, `1` loading, `2` ready, `3` failed); forward unchanged.
  - `signatureStatus`: optional `valid|invalid|unsigned` (absent = not verified, never unsigned). Attached only when the presented occurrence matches the cast's host `instance` + `generation >= reply.runtime.generation` and matches `playlist.id` (or `playlistURL` if either lacks an id). Omitted on unverified/disabled casts, new host instance, cached-copy fallback, `schedule_play`, future-only casts, controller `refresh: true`, or soft-refresh verdict change.
  - `overlay`: optional `{owner: "mint"|"setup", state, channelId?, pairingCode?, expiresAt?}`; omitted when nothing is showing (no `hidden` state). Mint fields appear only for `owner: "mint"`, `pairingCode`/`expiresAt` only when `state == "pairing_code"`.
  - `mediaHealth`: optional index-aligned array (`{state: "ok"|"unknown"|"broken"|"suspect", category?, reason?, layer?: "l0"|"play"|"l1", skipped, unskipped?: "expired"|"replayable"|"player"|"pending"}` — no URLs, timestamps, or counters; see `getMediaHealth` in [`controld-inbound-controller-messages.md`](controld-inbound-controller-messages.md)). Controllers must derive "Skip" badges from `skipped` (player's live `skippedIndices`), never `state`. Raw `outcomes` and `skippedIndices` are stripped.
  - `playlistSummary` (`id`, `itemCount`, `itemsDigest`, `itemIdsDigest`, `healthRevision`; `null` when nothing plays), `currentItem`, `currentItemHealth` (`ff1-control-v1.md` §9.1).
  - **Summary form:** omits `items`, `mediaHealth`, and `playlist` (list read via `getPlaylistItems` keyed by `itemsDigest`). Applied per sealed controller at seal time when opted in via `setStatusForm` (in-memory, 1 h expiry) **or** automatically when the full body would exceed the 4 MiB sealed wire cap (`statusform.MaxSealedNotificationBodyBytes` ~3 MiB for JWE notifications; `statusform.MaxSealedReplyBodyBytes` ~2.25 MiB for JWS-in-JWE replies). Plaintext copies are never truncated to summary form.
- `device_status` — device fields from `status.DeviceStatus.GetStatus` (screen rotation, Wi-Fi name, installed/latest version, volume, feature toggles, MAC info, best-effort `displayURL` = native player's device UI URI, never an artwork URL, optional `sleepSchedule`, always-present `deviceName`, optional `lastOutage: {start, end, class, count24h}` from netlog since process start).
- `mint_pairing_approval_request` — browser-session mint request and E2EE challenge (relayer-only).
- `mint_pairing_approval_outcome` — terminal mint-pairing outcome (relayer-only).

### LAN hub HTTP surface (port 1111)

`feral-controld`'s `hub` binds `0.0.0.0:1111` unconditionally when `enableHub` is set (default on). Every route passes through `hub/middleware.go` (in-flight storm cap `MAX_INFLIGHT_REQUESTS = 64` → `429`, logging, and authorization):

- **Local-source rule (`hub/localsource.go`):** every route (including envelopes and WebSocket) refuses non-local sources with `403 {"error":{"code":"lan_only"}}`. Local sources are loopback, RFC 1918, `169.254/16`, `fe80::/10`, `fc00::/7`, CGNAT `100.64/10` (Tailscale), or on-link to a device interface prefix read per request (`ff1-control-v1.md` §7.2).
- **Plaintext `/api/cast` (control protocol on):** admits controller tier (LAN-open set) + `showPairingQRCode` in `legacy`, and controller tier in `enrolled` while the owner's LAN switch (`setLanControl`) is open; owner-tier commands and all plaintext when closed return `403 {"error":{"code":"enrollment_required"}}` (see [`architecture.md`](architecture.md), "Deliberately-open LAN surface").

| Route | Method | Purpose |
|---|---|---|
| `/api/cast` | POST | Same JSON command envelope (`command` + `request`) as relayer, routed through `commandrouter`. Non-POST → `405`; storm gate may return `429`. Browser-originated requests → `403`, except `ff1Envelope` from a `chrome-extension://` origin. |
| `/api/status` | GET | Legacy device/setup status JSON, `contract: "1"`. Non-GET → `405`. |
| `/api/v2/status` | GET | LAN **pairing** surface: identical payload with `contract: "2"`. Old firmware 404s here (and omits mDNS `api` TXT), gating pairability. Non-GET → `405`. |
| `/api/screenshot` | GET | PNG of the active compositor output (`X-FF1-Capture-Source: wayland-compositor`; optional `width`/`height` ≤ 4096, max 8,294,400 px; 10 s deadline; single-flight; rejects browser-originated requests). With control protocol on: `403 enrollment_required` outside `legacy`; in `legacy`, `403 screen_protected` while a first-owner invitation is live (re-checked after capture). Non-GET → `405`. |
| `/api/notification` | GET → WS | WebSocket streaming outbound notifications (sealed per grant; plaintext status only per `ff1-control-v1.md` §9). Non-GET → `405`. |
| `/metrics` | GET | Cache-only Prometheus exposition: playback metrics, stage-0 network gauges (`net_link_state`, `net_wifi_signal_percent`, `net_wifi_link_info`, `relayer_connected`, `relayer_last_close_code`, `relayer_disconnects_total`), and Gate B legacy-relayer retirement gauges (`ff1-control-v1.md` §15.4: `relay_v2_connected`, `relayer_legacy_retired`, `control_state{state}`, `legacy_topic_present`, `device_claimed`, `reset_target_version_info{target_version}` from `/home/feralfile/.state/reset_target_version`, `"unknown"` if missing). **vmagent reserved-label warning:** never name a gauge label `job`, `instance`, `version`, `branch`, `cpu_model`, or `memory_model` — `run-vmagent.sh -remoteWrite.label` stamps those on every sample and VictoriaMetrics overwrites same-name scraped labels (so `reset_target_version_info` uses `target_version`, not `version`). |

The hub never carries `messageID == "system"` messages. For installation diagnosis (local source, ownerless device with no live invitation), `curl --fail http://<device-ip>:1111/api/screenshot -o screenshot.png` captures current compositor output; pair with `/api/v2/status` to distinguish LAN reachability from relay state.

An enrolled owner can request a preview via signed `ff1Envelope` on LAN `POST /api/cast` with `captureScreenshot` (optional `width`/`height` 1–512, default 512); the encrypted reply carries `{source, mimeType, width, height, sha256, data}` (base64 PNG), discarded if the invitation changes or the grant is withdrawn during capture.

**`GET /api/status` / `GET /api/v2/status` body:**

```json
{
  "device_id": "...",
  "version": "...",
  "branch": "...",
  "contract": "1",
  "claimed": true,
  "internet": true,
  "relayer_connected": true,
  "relayer_last_connected_at": "2026-10-14T02:00:00Z",
  "relay_v2_connected": true,
  "setup_state": "online",
  "connectivity": "...",
  "topic_id": "...",
  "control": {"v": 1, "state": "legacy|enrolled|locked", "profile": {"v": 1, "dev": "...", "gen": "...", "sig": {}, "enc": {}}, "lan": "open|closed"}
}
```

- `control` (`ff1-control-v1.md` §11) is present only when the control protocol runs (`profile` omitted when `locked`; `lan` present only in `enrolled`, absent = closed/unknown). Outside `legacy`, `topic_id` is `""`. `getDeviceStatus` and `device_status` carry the same block.
- `contract`: `"1"` on `/api/status`, `"2"` on `/api/v2/status`.
- `setup_state`: live provisioning state (`starting`, `online`, `offline_retrying`, `unprovisioned`, `ap_active`, `joining`; fallback `claimed`/`unclaimed`).
- `relayer_connected` / `relayer_last_connected_at` (UTC RFC3339 or `null`): cached legacy relayer state (no probe). `relay_v2_connected`: true while either v2 socket is up.
- `claimed`: mirrors mDNS TXT `claimed`.
- `topic_id`: served only while unclaimed; `""` once claimed (released app treats claimed + empty `topic_id` as `alreadyClaimed`).
- `branch` / `version`: from `ff1-config.json`.
- `internet` (WAN reachability from `feral-sys-monitord`) vs `connectivity` (LAN link state).

**Claim-QR parity:** all six base `device_connect` segments (`device_id|topic_id|internet|branch|version|setup_phase`) map from `/api/v2/status` (`setup_phase` = `pairing` when `claimed == false`; `topic_id` may be empty on v2 devices). The first-owner invitation appended to the on-screen QR is never served on `/api/v2/status` (`ff1-control-v1.md` §11, §14 rule 11).

**mDNS advertisement (`mdns`):** `_ff1._tcp` in `local.`, port `1111`, TXT `id`, `name`, `claimed` (always present), `api=2` (always present; discovery-time pairing gate). Link-keyed (up on any link, down on link loss); re-registers on claim or name change.

---

## SoftAP provisioning and captive portal

First-run and offline-recovery Wi-Fi provisioning uses a NetworkManager hotspot (`softap`) and a device-served captive portal (`portal`) driven by `provisioning` and `wifictl`. There is no BLE/GATT surface.

### The access point

- **SSID:** `FF1-<device_id>` (`device_id` from `/etc/hostname`).
- **PSK (WPA2):** random 8-digit numeric code, memory-only, shown on screen (QR and text), rotated on every raise *except* after a failed Wi-Fi join or a periodic recheck blink (so the configuring phone can auto-rejoin).
- **Connected stations:** only nl80211 `AUTHORIZED` stations (completed WPA2 handshake) count as connected.
- **Backend:** `nmcli device wifi hotspot con-name ff1-softap ssid <SSID> password <PSK>` (NM shared mode DHCP/NAT; gateway IP is not hardcoded). `Backend.PortalURL` reads active `IP4.ADDRESS` *after* `:80` is bound (never inside `Up`) to supply a direct `http://<gateway>` fallback URL that bypasses Android Private DNS/VPN/cellular.

### Captive portal HTTP endpoints

Binds `:80` (via base-image sysctl `net.ipv4.ip_unprivileged_port_start=80`). Every page inlines `portal/static/setup.css` so styling survives portal teardown on connect/rescan.

| Route | Method | Behavior |
|---|---|---|
| `/` | GET/POST | Network picker from pre-AP scan cache + always-rendered manual SSID input and "hidden network" checkbox (scan failure leaves manual entry). |
| `/connect` | POST | Form fields: `ssid`, `ssid_manual`, `hidden`, `password`. Non-blank `ssid_manual` wins over `ssid` (trimmed only for manual; `hidden` honored only for manual). Renders "watch screen" on accept, re-renders picker on reject. Non-POST → `303 /`. |
| `/status` | GET | `Cache-Control: no-store` JSON `{ "state": "idle"|"joining"|"succeeded"|"failed", "ssid?", "reason?", "message?" }`, surviving portal restarts across AP bounce. |
| `/rescan` | GET | Plain-HTML confirmation page (`rescan_confirm.html`; mini-browsers suppress `window.confirm()`). |
| `/rescan` | POST | Tears down AP, runs fresh station scan, re-raises AP (`rescan.html` sent before bounce). Non-GET/POST → `303 /`. |
| `/fonts/<name>.woff2` | GET | Serves embedded PP Mori fonts (`Content-Type: font/woff2`, `Cache-Control: max-age=3600`). Unknown/invalid paths return `404` (never redirected). |
| OS probe paths | GET | `/generate_204`, `/gen_204`, `/hotspot-detect.html`, `/library/test/success.html`, `/connecttest.txt`, `/ncsi.txt`, and any other unmatched non-root path return `302` to `/`. |

**Three-layer captive detection:**
- **DNS layer (image-shipped):** hotspot dnsmasq resolves all names to RFC 5737 TEST-NET `192.0.2.1` (`archiso-ff1/airootfs/etc/NetworkManager/dnsmasq-shared.d/captive.conf`, plus legacy `ff1.config`). A public-looking IP is required because Samsung One UI NetworkStack rejects captive detection when probes resolve to RFC 1918 private IPs.
- **NAT layer (image-shipped):** `/etc/nftables.conf` redirects `192.0.2.1:80` to local `:80` and `192.0.2.1:443` to a closed port (fast RST). Direct traffic to the hotspot's on-link gateway IP reaches `:80` normally.
- **HTTP layer (portal):** `302` on probe routes triggers the OS sign-in sheet.

### AP trigger state machine (`provisioning`)

States: `online`, `offline_retrying`, `unprovisioned`, `ap_active`, `joining`. Session policy (unbounded out-of-box, escalating recheck cadence for sustained offline, bounded unclaimed setup-incomplete episode, 30-min `user-requested` session, portal-activity deferral, wired exit) is implemented in `components/feral-controld/provisioning/session.go`.

- **Link loss, not internet loss:** any live external link (ethernet or associated Wi-Fi station, excluding `ff1-softap`) suppresses the AP. Unprovisioned devices raise immediately at boot assessment; provisioned devices wait for a sustained 5-minute confirmed link-loss window (or boot relocation check). Transitioning online tears down any raised AP.
- **Network health surface:** `/api/status`, `/api/v2/status`, and `getDeviceStatus` carry additive `network: {state, reason, ssid?, link, internet, deferred?}` (cache-only; no probe on read; full shape in [`controld-inbound-controller-messages.md`](controld-inbound-controller-messages.md)).
- **App-triggered setup (`startWifiSetup`):** replies `{ok, ssid}` or `{ok:false, code}` (`wired_link_active` | `busy`) before queuing the AP raise (app treats a timed-out send as success since dropping the station link can drop the reply). Relayer `getDeviceStatus` carries `contract: "2"` so apps identify v2 firmware off-LAN.
- **Join sequencing (AP bounce):** tears AP down before station join under a 120 s timeout; any failure re-raises the AP with the classified error on `/status`. Pre-join stale-profile cleanup matches target SSID and deletes only PSK/open profiles (never 802.1X).

### Setup narration states

`setupui` sends 12 states to `feral-display` via `overlay.set`: `softap_qr`, `joining`, `join_failed`, `updating`, `claim_qr`, `ready`, `hidden`, `scanning`, `finalizing`, `factory_reset`, `connecting`, and `setup_error` (accepted by `components/feral-display/protocol/schema.json`). `connecting` and `setup_error` carry human-readable prose in `reason`.

### Claim QR (`device_connect` URL)

```
https://link.feralfile.com/device_connect/<device_id>|<topic_id>|<internet>|<branch>|<version>|<setup_phase>
```

- Pipe-delimited string (fixed field order and `|` separator — coordinate any change with mobile app).
- Only `branch` is URL-encoded (`/` → `%2F`); `internet` is `"true"`/`"false"`; `setup_phase` is `"pairing"`.
- With the control protocol on ([`ff1-control-v1.md`](ff1-control-v1.md) §11): appends `|<inv>|<thumb(sig)>|<thumb(enc)>|<gen>` outside `locked`, plus `|<exp>|<sig>|<enc>|<host>` (invitation expiry, compressed SEC 1 keys, private/link-local IPv4 or empty) when a live invitation is shown on a v2-dialing device (~350 chars; cross-language test vector in `control/testdata/fixtures/claim_qr.json`).
- **`showPairingQRCode` lifecycle:** `show=true` runs the mandatory pre-claim OTA gate and paints the QR only on `no-update-needed`; `show=false` records `ready` before hiding the overlay.
- **Auto-claim retries:** online-triggered claim retries cheap failures on 30 s → 5 m backoff and exhausted update-ladder failures on 1 h → 24 h backoff (preempted down to 5 m on a subsequent online/topic event while parked); never gives up while running.

---

## Current-v1 backward-compatibility posture

These rules preserve devices on current-v1 or rollback images until explicit retirement gates close (`ff1-control-v1.md` §15):

1. **Additive changes are always safe** (new D-Bus methods, JSON fields, hub/portal fields, relayer command types).
2. **Never rename or remove existing methods or fields** without a version bump or coordinated multi-service release.
3. **Never change D-Bus signal payload shapes** without updating all subscribers in the same PR.
4. **Portal, hub, and mDNS wire surfaces** (`ssid`/`password`, `/status`, `/api/status`, mDNS TXT keys) evolve additively; `contract` is the breaking-change escape hatch on `:1111`.
5. **Relayer command field names** (`command`, `request`) are shared with web/mobile clients — never rename uncoordinated.
6. **Claim QR `device_connect` pipe string** has fixed field order and `|` separator.

---

## FF1 limits

These are limits of the FF1 set by this firmware. **None is a DP-1 rule.** This is the single list; other sections and docs point here.

| What | FF1 limit | Past it |
|---|---|---|
| Items in one playlist | 10,000, as the player reports it (`control.limits.playlistItems`) | refused, `playlist_invalid` |
| Playlist size as the player serializes it | 16 MiB (`control.limits.playlistBytes`) | refused, `playlist_invalid` |
| One item as compact JSON | 64 KiB; a `data:` source over 16 KiB is not counted, the rest of its item is | the playlist is refused, `playlist_invalid` |
| Item `source` at cast time | 16 KiB; a `data:` source is bounded by the playlist size instead | the playlist is refused, `invalid_params` |
| Playlist `id`, `title`, `curator`, `dpVersion`, `slug`, `created`; item `id`, `title`, `slug`, `license`, `ref`, `refHash`; `metadata.title` and each artist name | 4,096 bytes each | refused, `playlist_invalid` |
| Item `mimeType` / `display.background` | 256 / 64 bytes | refused, `playlist_invalid` |
| `metadata.artists` | 128 entries | refused, `playlist_invalid` |
| `display.margin` | a number up to 16,384; a CSS string of at most 96 bytes, each length up to 16,384 and each percentage up to 100 | refused, `playlist_invalid` |
| `playlistUrl` sent with a cast | 16 KiB | refused, `playlist_invalid` |
| Inline document before decoding (LAN hub body, relayer frame, control v1 compact form) | 4 MiB | refused |
| Document fetched by URL, and each `dynamicQuery` response | 16 MiB | the fetch fails |
| `dp1_call_gz` document once inflated | the smaller of the player's byte cap and 16 MiB (`control.limits.inlineBytes`) | refused |
| Items of a `dynamicQuery` or series playlist in its first cast | 255 | the rest are left out of that cast; a later refresh is bounded by the player's caps |
| `signatures[]` entries verified | 16 | verdict `invalid` (`too many signatures`); the document is not played |
| Signature `alg` / `role` / `kid` | 32 / 32 / 256 bytes | verdict `invalid`; the document is not played |
| Playback plan the device adds to a cast (title cards, display settings) | 64 KiB per item with its plan entry, 16 MiB in all | the cast is sent without a plan; the playlist must still be within the player's limits above |
| Items one offline `downloadPlaylist` queues | 255 | the rest are not queued; the playlist record stays whole |
| Source URL of an item cached for offline use (`data:` excepted) | 2,048 bytes | that item is not downloaded |
| Sources in one offline cache status request | 1,024 | `invalid_request` |

`metadata` and `display` bounds apply everywhere those blocks appear (item, `defaults`, `override`, manifests). Before the connected player reports its caps (and on firmware before feral-file#3597 step 3), `control.limits` advertises 4,096 items and 1 MiB ([`ff1-control-v1.md`](ff1-control-v1.md) §11).

---

## Error Payload Conventions

### Content policy commands

`getContentPolicy` accepts `{}`. `setContentPolicy` accepts `{"showMatureContent":bool,"strictPersonal":bool}` (controllers cannot set operator-owned `blockUnratedCurated`). Success is reported only after atomic persistence and awaited acknowledgement from the current player generation:

```json
{"ok":true,"contentPolicy":{"version":1,"showMatureContent":false,"strictPersonal":false,"blockUnratedCurated":false},"active":true}
```

Unsupported/unsynchronized players return `ok:false` (`unsupported` or `contentPolicyUnavailable`), never a false `active:true`. Optional `contentContext` (`curated` default, or `personal`) on `displayPlaylist` sits outside the signed DP-1 document and is preserved across refreshes and `displayAt`. `retireBlockedCurrent:true` is a daemon-to-player refresh-only flag (sent only beside `refresh:true`, never by controllers).

Optional `startItem: {id?, source?}` on `displayPlaylist` opens playback on a matching work without modifying the signed document:

```json
{
  "command": "displayPlaylist",
  "request": {
    "intent": { "action": "now_display" },
    "playlistUrl": "https://feed.example/playlists/abc",
    "contentContext": "curated",
    "startItem": { "id": "<item id>", "source": "<item source>" }
  }
}
```

`feral-controld` forwards `startItem` verbatim (only rewriting an onchfs `source` spelling to the matching item's device-local source when no exact string matches). The player matches by `id` first, then `source`. Absent, malformed, or unmatched values fall back to the start of the list (never rejected). Ignored on `refresh`, not retained across `displayAt`/refreshes/history/boot, and rejected on display-role site grants (`ff1-control-v1.md` §5.7 admits `intent` and `dp1_call` only).

### D-Bus errors

Use `dbus.NewError(message, []interface{}{})` (human-readable string, empty error body slice; no structured data).

### DP-1 schema conformance

Every path that plays a playlist runs `dp1.CheckPlayable` on bytes as received or stored (core + playlists + content-rating extensions; duplicate JSON object keys refused). Refusal returns `playlistInvalid` with JSON pointers only. Signatures are judged separately by `sigverify`. `items` may be empty only beside `dynamicQuery`.

**Compressed inline documents (feral-file#3597):** sealed requests may carry `dp1_call_gz` (base64 gzip) instead of `dp1_call`, advertised via `control.features: ["dp1_call_gz"]`. Resolved once in `commandrouter/inline_gz.go` (after `control.Permits`, before any `dp1_call` reader), never accepted on plaintext, and capped at the smaller of the player's cap and `dp1.MaxInflatedInlineBytes` (`ff1-control-v1.md` §10).

**Temporary ff-app exemption (`dp1/inline_exemption.go`):** inline documents (`dp1_call` and documents rebuilt from one) use `dp1.CheckInlineCast`, temporarily permitting non-UUID playlist/item `id`, `created` without timezone offset, playlist `title` > 200 chars, and empty `items` beside legacy `dynamicQueries`. Fetched URL documents get none of this. Remove once fixed ff-app is `required_version`.

Playlists without `id` are keyed under `offlinecache.PlaylistRecordKey`.

### DP-1 signature verification contract notes

`feral-controld` verifies every `displayPlaylist` document with dp1-go's §7.1 verifier and reports `signatureStatus` (`valid|invalid|unsigned`), `signers[]`, and `legacySignature` on cast replies (and `signatureStatus` on `player_status`; wire shapes in [`controld-inbound-controller-messages.md`](controld-inbound-controller-messages.md)). Verification runs over raw wire/fetched bytes (JCS-canonicalized; inline uses verbatim `Command.RawArguments`), never the typed struct or post-hydration items. Bounds are listed in "FF1 limits" (`sigverify.MaxDocumentBytes` tracks the largest ingress, 16 MiB; streaming cap prevents unbounded per-entry crypto). Verdicts are cryptographic only, not trust anchoring.

The native playback plan's `original` carries admitted DP-1 ID, raw pre-hydration SHA-256, and verification status (`unchecked` when disabled or for separately authenticated capsules; omitted on cached copies whose bytes fail verification).

**Supported algorithms:** `ed25519` and `eip191` (`did:pkh`). Any other `alg` (e.g. `ecdsa-p256`) verifies as `invalid` (`unsupported alg`).

**What plays (DP-1 core v1.2.0 §7.1):** with `signatureVerification.disabled: false` (default), a document plays only when a `feed` or `curator` signature verifies, every `agent` signature verifies, no checked signature fails, and all bounds pass (partial trust §7.1.3 and `ts` check §7.1.1 are not implemented). A legacy `signature` alone verifies against the final origin's `/.well-known/jwks.json` (Ed25519) or capsule signer (inline has none and is refused). Refusal returns `sigInvalid` (§14) to the sender only, leaving the current screen untouched. Documents derived from an admitted document and stored dynamic downloads (verified at download) are not re-verified; first enablement establishes `commandrouter.SignatureBaseline` to clear pre-verification casts and refuse pre-baseline history replays.

### DP-1 `dynamicQuery` resolution

Dispatched by `responseMapping.itemSchema`:
- **`dp1/<major>.<minor>`** (or absent): dp1-go offset-paged hydration (`{{limit}}`/`{{offset}}`). Invalid items are discarded (logged with pointers); zero valid items returns `playlistInvalid`; stops after 255 discarded items.
- **Any other schema** (including retired `raster/tokensOwned/1.0`, removed in feral-file#3576): refused before any request with `dp1.ErrUnsupportedItemSchema`.
- **Static items + `dynamicQuery` (playlists extension §4.6.1):** casts static items immediately, then appends query results via soft refresh; carries `ffQueryAppended` to prevent duplicate appends across restarts.
- **Unknown item fields:** preserved on re-encode at item top level only (not on query/catalog items); `ff*` and `resolvedManifest` are reserved device fields.
- **`margin`:** pixels or `px`, `%`, `vw`, `vh` (core §4); other units refuse the playlist (owner display settings keep CSS lengths).
- **Legacy top-level `dynamicQueries`:** refused before any request with `dp1.ErrLegacyDynamicQueriesUnsupported` when no spec `dynamicQuery` is present.

### DP-1 `seriesRegistry` expansion (art catalog)

**Network (`contract.chainId`, DP-1 v1.2.0, dp1#69):** `chain` is a family (`evm`, `tezos`); `chainId` is CAIP-2. Malformed `chainId` (non-CAIP-2, missing `chain`, mismatched namespace, `tezos:mainnet`, any `bitmark` value) refuses the document (`playlistInvalid`) or drops the query/catalog item. Absent `chainId` stays unspecified (no assumed mainnet default). `chainId` does not scope onchfs reads. Derived documents emit `dpVersion` `1.1.0`. Series grouping key: family + `chainId` + address + `seriesId`.

Only whole-series items (`contract.seriesId` set, `tokenId` absent) expand (matching art-catalog-service's `isSeriesItem`).

- **Route & allowlist:** `GET {base}/api/v1/playlists/<playlist>/items/<item>/editions?limit=<n>` (reads `items` and `total` only). `https` required; host must match closed literal `CATALOG_HOSTS` allowlist (default `https://catalog.feralfile.io`; never suffix-matched).
- **Degradation:** catalog errors or missing playlist `id` keep the representative item as-is rather than failing the cast.
- **Bounded work:** at most `maxSeriesPerPlaylist` (255) calls under one `seriesExpansionBudget` wall-clock deadline (shorter `DefensiveSeriesExpansionTimeout` for status re-derivation).
- **Select first, then expand:** `dp1.ResolveSeriesCastPlan` evaluates `displayAt` (`dp1.DueItems`) first, expanding/narrowing/counting only due items; future cohorts stay unexpanded until `displayAt` cutover triggers an immediate refresh pass (`playback.update`).
- **Download & offline:** `dp1.ResolveSeriesDownloadPlan` queues due items then upcoming days soonest-first (representatives first, then remaining editions under the 255 cap). Cache stores raw playlist + per-series catalog responses so offline resolution matches online and advances across midnight. Periodic refreshes preserve a `random`-mode series's active edition until the setting changes, a new cast picks another edition, or that edition leaves the catalog.
- **Field inheritance:** curation fields come from the item in hand (`displayAt` reset and re-applied; `contentRating`/`contentReasons` are asymmetric — may only tighten toward withholding, never downgrade a stricter edition rating). Playback settings (`duration`, `license`, `display`, `override`) stay as merged by the catalog; `repro`, `title`/`slug`, `ref`/`refHash`/`inlineManifest` stay the edition's.

### Series playback resolution (feral-file/ffos-user#425)

Series narrowing runs in `feral-controld`, not the player (player receives ordinary DP-1 items):
- **Precedence:** nullable device override (`setSeriesPlayback`/`getSeriesPlayback`, atomic file in `.state/`, cleared on factory reset) > item's `seriesPlayback` (from raw bytes) > `full`.
- **Modes:** `full` (all editions), `first` (representative), `random` (one pick at cast/narrow time, no per-loop re-roll). `single`/`multi` series without distinct editions (`HasDistinctEditions() == false`) always narrow to the representative.
- **Status & re-display:** active override rides `deviceSettings.seriesPlayback` (controld-owned; omitted when unset) on `player_status` and `checkStatus`. Changing the setting re-narrows the retained `CastPlan` and re-displays without a second catalog fetch (pure persist if no series cast is active).

### Relayer errors

Executor failures are generally logged without an RPC error reply unless standardized below.

**Command-storm rejection (standardized):** RPC reply body (reliable from `commandrouter`; best-effort when shed by relayer under dispatch saturation):

```json
{
  "error": "rate_limited",
  "command": "displayPlaylist",
  "message": "human-readable reason"
}
```

LAN hub returns HTTP `429 Too Many Requests`. Treat as "device busy" and back off; command was not applied.

**Dead-source display rejection (standardized):** `displayPlaylist` whose every resolved item is definitively unreachable (accept-time L0 probe or conclusive `broken` store record) returns a reliable RPC error:

```json
{
  "ok": false,
  "error": "sourceUnreachable",
  "command": "displayPlaylist",
  "message": "sourceUnreachable: no playlist item source is loadable (item 0: HTTP 400; item 1: HTTP 404)"
}
```

- `ok: false` is contractual; `error` matches DP-1 §14 `sourceUnreachable`. `message` names items by index + HTTP status or closed `mediahealth.Reason` code (capped at 10 + `and N more`), never source URLs.
- LAN hub returns HTTP `422 Unprocessable Entity` with the same `message` text. Command is not applied (caller-input error).
- **Carve-outs (never rejected):** `displayAt`-scheduled playlists (unprobed), and playlists with ≥1 confirmed cached offline item whose replay scope arms ≥1 source. Non-definitive errors (network, timeout, 401/403/406/407/408/416/429, 5xx) fail open.
- Partially dead playlists play; broken sources are pushed via `brokenSources.set` (`brokenSources.v1`) so the player skips them. Operator kill switch: `{"mediaHealth": {"disabled": true}}` (legacy `sourceProbe.disabled` aliases it).

### Command-storm protection

Enabled by default across relayer and LAN hub (internal lifecycle flows bypass it). Optional `commandStorm` config:

```json
{
  "commandStorm": {
    "disabled": false,
    "maxConcurrent": 16
  }
}
```

Command weights clamp to `maxConcurrent` (default `16`). Media-health probes enforce their own independent 8 MiB header/TLS parsing budget (64 KiB / 128 header-field cap, 32 × 256 KiB semaphore units: 1 HTTP / 4 HTTPS); `commandStorm.disabled: true` does not disable that probe budget.

### Provisioning join errors

Join failures are classified by `wifictl` as auth (wrong password), SSID-not-found, timeout, or unknown, surfaced on captive portal `GET /status` (`state: "failed"`, `reason`, `message`) while the AP re-raises for retry.

---

## Timeout and Retry Expectations Across Service Boundaries

### D-Bus call timeouts

| Caller | Callee | Method | Timeout |
|---|---|---|---|
| `feral-controld` | `feral-sys-monitord` | `GetConnectivityStatus` | 7 seconds |

Log timeouts and fail or fall back explicitly — never swallow silently.

### Relayer connection

Conditional on reachability (`GetConnectivityStatus` == true) only — never gated on a persisted `TopicID`. Connecting with an empty topic is the designed topic-assignment path (`messageID == "system"`). Offline devices wait for `connectivity_change`.

### OTA gate (`otagate`)

Single-flight across all three entry points (`singleflight` key `"ota"`), driven locally via the updater systemd unit with in-memory `Mode`/`Result` and permanent-failure latch:

- `RequestUpdate` (`updateToLatestVersion`, mode `Available`): ACKs immediately and runs detached.
- `EnsureLatestBeforeClaim` (mandatory pre-claim check, mode `Required`).
- `EnsureLatestAtStartup` (settled-device boot check, mode `Required`): wired only when controld starts within 2 min of boot, re-checked against a 30 min entry window, retries `VersionCheckFailed` up to 8 times before deferring to the nightly timer.
- **Ladders:** version check = 3 attempts (2 s wait, 10 s per-request timeout; never latches); update spawn = 3 attempts (2 s / 4 s transient backoff; permanent or final failure latches and fires `OnPermanentFailure`, cleared on explicit retry). Permanent vs. transient classification matches exact updater script messages (`classifyUpdaterMessage`).
- **Narrator policy on `OnPermanentFailure`:** decided from live claim state — unclaimed paints `join_failed`, claimed hides a stuck `updating` overlay (never paints `join_failed`). A 5-minute post-ladder watchdog hides a stuck `updating` overlay if an expected reboot never lands.

---

## Protocol Invariants Agents Must Not Break

1. The relayer `messageID == "system"` path is the canonical source of the device's `TopicID`. Do not add a second path that sets `TopicID` without going through this flow.
2. The `TopicID` is read from local state (`controld.state`); never reintroduce a cross-process `GetRelayerTopicID` D-Bus RPC.
3. `sysmetrics` signal body is a JSON-encoded `[]byte`; adding fields is safe, removing/renaming is breaking.
   - Prefer `gpu.gpu_busy` for utilization (`current_frequency / max_frequency` is only a clock-ratio fallback).
   - `dimm` and `nvme` (`{current_temperature, critical_temperature}`, Celsius, 0 if no sensor limit) are omitted when no current reading exists — consumers must treat absence as "no reading", never as `0`.
4. `connectivity_change` signal body is a single `bool` and must stay a single `bool`.
5. The claim QR `device_connect` pipe string keeps its fixed field order and `|` separator without a coordinated mobile-app release.
6. LAN hub `POST /api/cast` accepts the exact same command envelope as the relayer and shares `commandrouter`.

### Read-only mint-pairing session state

`getMintPairingSession` is an owner-only, in-process snapshot of mint-pairing session state, independent of screen overlay state. It must perform no broker or player I/O and must not start, cancel, renew, or re-display a session. Session workers own cleanup; querying an expired device-created session reports none without canceling it. Wire schema: [`controld-inbound-controller-messages.md`](controld-inbound-controller-messages.md).
