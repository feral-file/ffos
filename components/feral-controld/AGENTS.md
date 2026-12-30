# Agent Notes: `feral-controld`

Scope: `components/feral-controld/**` (root `AGENTS.md` also applies).

## Reading `§`-citations

Code comments cite retired design docs by `§` number as historical rationale — do not delete them. Read via git if needed:
- `git show ca6a204:docs/network-recovery-ux.md` and `git show ca6a204:docs/app-triggered-wifi-setup.md`
- `git show 47f2a405:docs/player-session-recovery.md` (`design doc §N`) and `git show 47f2a405:docs/wan-outage-observability.md` (`plan §N` / `plan branch X`)
- Durable contracts (`docs/api-design.md`, `docs/ff1-control-v1.md`, `docs/controld-inbound-controller-messages.md`) and live code/tests always win over stale `§`-citations.

## Purpose & native host boundary

`feral-controld` owns external connectivity/command routing (`relayer`, `commandrouter`, `devicectl`, `playercontrol`, `playerlink`, `hub`) and the in-process setup/recovery domain (`softap`, `portal`, `provisioning`, `wifictl`, `otagate`, `setupui`), consuming D-Bus signals/RPCs from `feral-sys-monitord`. Keep those two domains cleanly separated and never absorb recovery policy that belongs in `feral-watchdog`.

Every kiosk (`feral-display`) call uses typed operations over the `playerlink` Unix socket (`playercontrol.Native`) — never JavaScript, `window.handleCDPRequest`, or DevTools. `playercontrol` compiles playback plan v1 (`../feral-display/protocol/playback-plan.md`): controld owns DP-1 admission, verification, title cards, QR selection, and source bindings; display owns rendering, `displayAt` scheduling, and allowed local settings. The former CDP client, page session, boot recovery, and kiosk Fetch replay are deleted — do not reintroduce them. The only DevTools client left in `feral-controld` drives `offlinecache`'s separate capture Chromium (`:9223`).

## Non-negotiable boundaries & amendment hazards

### Factory reset (`resetStaged` latch)
- `clearPersistedClaim` arms what `resetStaged` guards (auto-claim repaint and root-subvolume writes that survive a rollback).
- **Never close the live relayer on reset:** closing forces a topic-less reconnect whose fresh-topic edge re-enters auto-claim (repainting the claim QR over `factory_reset`) and drops the command's ack.
- **Never drop the stuck-reset watchdog:** `set-factory-boot.service` is `Type=simple`, so `systemctl start` returns before `factory_reset.sh` runs `bootctl set-oneshot`; without a timeout release, a failed reset strands the unit refusing every command.
- Keep the guard in `commandrouter.Process` (covers all transports and all four command families). Any command in `servedDuringFactoryReset` must have no persisted write, screen ownership, or boot staging.

### Provisioning (`provisioning`, `wifictl`, `softap`, `portal`)
- **Autoconnect suppression belongs to `applyRescan`'s call frame only.** Session landings (`endUserSession`/`releaseAPForLanding`) rely on NM autoconnect; widening the window breaks recovery. Portal `CachedScan` must stay cache-only (never call `nmcli`).
- Keep the autoconnect fail bias: fail open on suppress error, tick-latch on restore error, first-tick self-heal, never condition restore on suppress success, and pay any outstanding restore on a fresh bounded ctx in **both** the loop's `ctx.Done` branch and `Stop` (`payOutstandingAutoconnectRestore`) *before* unbounded AP teardown. Never use `nmcli connection down` (leaves a sticky manual-down block).
- **Escape-policy evidence separation:** link-present (`setup-incomplete` episode) and link-absent (recheck cadence) evidence must never share state; every teardown must land on a named narrated-or-silent reason; `ff1-softap` is excluded from external-link checks; unknown claim state fails safe as claimed.
- Call `Backend.PortalURL` only *after* `:80` is bound (never inside `softap.Up`) so fast phone rejoins do not RST captive probes.

### Relayer (`relayer`, `relaywire`, `relay_v2.go`)
- **v2/legacy isolation:** relay v2 runs two independent instances — keyed `thumb(devSig)` and public device-ID channel (dialed in every state; never stop dialing it). Keep `v2KeyedConnected` (claim-QR remote wait) separate from `v2AnyConnected` (notifications/status/metrics); keyed clients must never depend on the public channel's state. v2 failures stay local (never exit controld or touch legacy metrics).
- **Mutex & wake ordering:** on the online edge, call `WakeV2` *before* any legacy relayer call (even `IsConnected` waits on a legacy handshake). `WakeV2` must never block: keep its attempt counter under `v2Mu`, never under the relayer mutex held across `Connect`.
- **Legacy retirement:** permanent dial errors (404/410, NXDOMAIN, bad URL) or empty endpoint latch `ErrLegacyRetired` (1m→1h probe + once per online edge via `AllowRetiredProbe`). Never reintroduce per-heartbeat redial or `os.Exit`.
- **Pacing & dedupe:** relay v2 replies use `Peer.SendReply` priority over notifications; `deviceSession.write` holds `paceMu` across both wait and socket write (never reserve start times up front, which bursts past 1 MiB/s); receipts use unpaced `writeNow`. `status.hashView` and `controlgate.sameSnapshot` must both exclude `runtime.media` in lockstep.

### Player link (`playerlink`)
- Speaks player protocol v2 (`ReferenceVersion`) only.
- **Snapshot vs. watch doc-fetch rule:** `Client.Snapshot` returns `PlaylistRef` only (no fetch — fences, readiness, input, and controls must not depend on doc reads). Only `SnapshotWithPlaylists` fetches digest-verified docs via `playlist.get`. **`Watch` deliveries leave playlists unfetched** — a new watch reader must resolve them itself. Copy memoized items from `status.NativePlayer` before mutating.
- **Limits & framing:** advertised limits (`control.CurrentLimits`) come from player `hello` (`control.SetPlayerLimits`, defaulting to 4,096 items / 1 MiB until received). `playerlink` refuses frames over `maxFrameBytes` before writing (`ErrRequestTooLarge`) so held input survives.

### LAN hub (`hub`) & control authorization (`control`, `controlgate`)
- **Single middleware chokepoint:** `hub` binds `:1111` unconditionally when `enableHub` is on (default on — never re-gate on WAN/relayer). Every route crosses `hub/middleware.go` (storm cap, `hub/localsource.go` → `403 lan_only` on every route including envelopes/WS, Host/browser checks, screenshot check). Add cross-cutting auth there or in `control/policy.go` (§7.2), never per-route.
- **Topic & screen secrecy:** never serve `topic_id` on any LAN payload of a claimed device. Refuse `/api/screenshot` when owned (`403 enrollment_required`) or while a first-owner invitation is live (`403 screen_protected`, re-checked after capture); void invitations whenever the QR hides/replaces.
- **Control authority (`control`):** transport-independent (`importlint_test.go`). Strict parse of `.state/control/` (corruption → `locked`, never silently `legacy`). Persist replay window (`tmp+fsync+rename+dir-fsync`) **before** reporting admission. Fails closed on config: existing `.state/control/`, `control.new/`, or `control.retired` forces protocol on regardless of `controld.json`. Retire writes `control.retired` *before* deleting `.state/control/` (failed retirement fails reset). Keep `lan.json` separate from `grants.json`. Never enable `control.enabled` on a channel whose OTA path lacks `ota-control-state.sh`.
- **Tiers, plaintext, v2 enroll & Claim QR:** controller tier (`control/tiers.go`) = LAN-open set (add a command only if the next command can undo it). `Gate.Plaintext` refuses `commands.AmbiguousTopLevel` and decodes from policy-judged `RawArguments`; relayer denials keep `{"ok":false,"error":"<code>",...}`. `RelayV2.Handle` admits only `showPairingQRCode` with exact `{"show":true,"purpose":"enroll"}` in `legacy` (never `show:false`), gated by `SetShowCodeHook` (unwired refuses; 3/boot cap). Emit Claim-QR key fields (10–13) only on v2-dialing devices (`claim_qr.json` vector); keep `invitationMinRemaining`/`invitationRefreshLead` at half of `invitationTTL` under one lock.

### Observability (`netlog`, `playerlog`, `netmetrics`, `mdns`)
- **`netlog`:** JSONL ring under `~/.logs/netlog/` (≤8 MB, 7d prune, fsync per record). Stay **observe-only** (never feed recovery), never elevate classified outages to `logger.Error` (distorts remote severity), never emit a confident class from unknown/error evidence.
- **`playerlog`:** tails `~/.logs/chromium.log` and emits fixed component labels + level only (`classify.go`). **Raw line text must never leave the device** (URLs, console output, paths); add fixed table labels, never derive from line text.
- **`netmetrics`:** Wi-Fi BSSID digest **must stay salted with `/etc/machine-id`** (unsalted MAC hash is reversible/geolocatable). Cache-only scrapes (no probes). Pure producer: no recovery decisions, no imports of `relayer`/`status`/`provisioning`. Never name a label `job`, `instance`, `version`, `branch`, `cpu_model`, or `memory_model` (overwritten by vmagent).
- **`mdns`:** **link-keyed** (independent of WAN/relayer); re-register on claim flip or name change; keep `api=2` pinned to hub v2 contract. Instance label falls back to serial if >63 octets or containing `.` or `\` (RFC 6763 §4.3; zeroconf does not escape).

### Content paths & chain resolvers (`contentpath`, `uarewrite`, `onchfs`, `web3`, `ipfs`, `arweave`, `tezosstorage`)
- **`contentpath`:** single `/ipfs/<cid>` and Arweave path parser across `uarewrite` and `mediahealth` — never duplicate path rules. `SlashBeforeQuery` converts bare CID + query to directory form (host navigates directory form, L1 synthetic 301, offline 302 alias). One playability registry `contentpath.SourcePlayability` (pinned to `ff::loadable_source` via `source_playability.json`). One device-local predicate `IsDeviceLocalSource` / `DeviceLocalSourceScheme` (`contentpath/devicelocal.go` lists the 5 files for a new scheme — never add scheme-specific checks at call sites).
- **`uarewrite`:** host matching stays **literal** (never suffix); `NewFromOperatorHosts` salvages bad entries; replacement is deliberately not `ipfs.feralfile.com` (`NoFetch=true`).
- **`onchfs`:** derive file address by chain (EVM = chunk list, Tezos = content — never accept either); never race Tezos against EVM for unknown chain. Hostile RPC decoding: refuse values > answer size, clone content, bound total dir names, read duplicate inodes once.
- **`web3`:** no content address — pin one block, compare a second node when reachable (`ErrDisagree` on mismatch), check `eth_chainId`, hostile ABI decoding, content type from URL extension only (never sniff).
- **`ipfs` (`feral-ipfs` unix socket):** item `source` never changes; strip sender-supplied `ffLocalSource`; `.ipfs.invalid` never reaches the network; stage whole and publish atomically; bound sizes/counts/depth + 5 GiB free disk + never write content filenames to disk. `start-ipfs.sh` pins `ipfs.feralfile.com` peer ID; never add a gateway host.
- **`arweave`:** verify against tx/item id, no redirects, `MaxWorkBytes` cap (ANS-104 uses gateways as accepted risk).
- **`tezosstorage`:** mainnet-only, block-pinned two-node check (`ErrDisagree`), capped GETs, content type from key extension only (never gunzip or follow URI).

### Media health (`mediahealth`)
- **Crash-safe open (`store_open.go`):** read-only `tx.Check` must run *before* any write tx (write tx on a damaged freelist loops forever); `ErrStoreCheckRunaway` is the only fatal error (exits so restart opens a fresh store).
- **Isolation & pacing:** never build an HTTP client in `mediahealth` (`importlint_test.go`; uses `offlinecache.NewMediaHealthFetcher`). Keep one shared `HostLimiter` on `Prober` across preflight and lookahead.
- **Fail-open, no-URLs, play evidence:** only conclusive `broken` skips/rejects; transient answers (401/403/406/407/408/416/429/5xx/timeouts/caller-ctx) fail open. Source URLs stay on-device (redacted labels only on all external surfaces/logs). `CategoryOf` and `Record.Issue` are closed vocabularies. Lookahead is the only writer outside preflight/outcome drain and never probes current item or `data:`. Never infer failure from `renderStatus`; drop device-local/offline play outcomes. `player_status.mediaHealth[].skipped` reflects player `skippedIndices` (never derived from `state`). Gateway overrides (`servedBy`) target only configured gateway origins + original path/query and drop on `broken`.
- **L1 (`mediaHealth.l1.enabled`):** render only while asleep (`PlayerAsleepSince` ≥ `minAsleepSeconds`) and admission gate admits, in a fresh profile (`downloader.acquire(ctx, true)`). **L1 writes `suspect`, never `broken`/skip.** Keep `goimagehash` pinned (pHash bit order is persisted).
- **`WallCapture` (`mediaHealth.wallCapture.enabled`):** (1) new device UI over artwork must mark `Presentation::draw` covered/masked (`frame_layout.hpp`); (2) never hide tombstone for a clean frame; (3) `renderedFrame` never heals L0/fetch `broken` or overrides an open 400/404/410 HEAD run; (4) opaque embed `ready` must not end `frameRunOpen`; (5) keep off by default until measured. Render negatives conclude `broken` only under `renderConclusive` + corroboration; learned fingerprints come **only** from a wall frame over an open 400/404/410 HEAD on the active gateway (3 distinct works to promote; never L1).

### Offline cache (`offlinecache`)
- **Separate capture Chromium (`:9223`):** never merge with the kiosk browser.
- **`captureWrapperArgv` (`env -u DBUS_SESSION_BUS_ADDRESS taskset -c <cpus>`):** load-bearing — without `env -u` Chromium escapes its systemd scope; without `taskset` `AllowedCPUs=` is inert (no delegated `cpuset`).
- **`sourceguard.go` security boundary:** blocks loopback/LAN/`file://` across `Classify`, `dialContext`, `checkRedirect`, capture Fetch + child targets, L1 renderer, and `dp1.NewGuardedHTTPClient` (keep `198.18.0.0/15` admitted for Clash/sing-box/Surge fake-IP routers). Accepted browser-only residuals: DNS rebinding and WS egress. Keep `dp1`'s `cappedBody` around `dynamicQuery` responses.
- **Deadlines, MIME, resources, materializer & `displayed`:** keep `classifyItemTimeout` and `classifyPhaseCeiling` separate (`classifyConcurrency = 16` measured on-device). `Resource.ContentType` holds the origin's **declared** header only — never CDP `response.mimeType` (post-sniff `text/plain` breaks headerless CSS offline; sniffed value stays in `sniffedContentType`). `resourceGate` and `headlessLimits` are coupled via `finalizeOptions`; keep `WatchdogCriticalCPUTempC`/`WatchdogCriticalMemoryPercent` synced with `feral-watchdog`. With `Service` active, `DeviceLocalMaterializer` never runs GC; publish under `publishGuardStore` (preserve unwrap in `newDiskBudgetFromStore`). Hide automatic captures from controller status (`hideAutomatic=true`), except `HasReplayableItem` (`false`). `downloadPlaylistItem`'s `displayed` selector (`offlinecache_displayed.go`) must stay persistence-free on its own.

### Signatures, schema, `dp1_call_gz`, and `statusform`
- **`sigverify` raw-bytes & fence:** verify raw fetched bytes (`dp1.fetchPlaylist`) or verbatim `Command.RawArguments` — never typed `dp1.Playlist` or post-hydration items (cached copies carry no verdict). Write `sigverify.Active` only inside `WithPlayerPush`, clear before every replacing send and on `SetGenerationHook` / `schedule_play` / future-only / controller `refresh:true` / `ReconcileSoft` verdict change; never fall back to playlist id or URL alone.
- **DP-1 schema & queries:** gate every playback path with `dp1.CheckPlayable` (or `CheckInlineCast` while `dp1/inline_exemption.go` remains). Never reintroduce legacy `dynamicQueries` indexer or Raster/keyed vendor calls.
- **`dp1_call_gz`:** resolve once in `commandrouter/inline_gz.go` (after `control.Permits`, before any `dp1_call` reader), hand-splicing `RawArguments` (never `json.Marshal`, which HTML-escapes signed bytes). Never accept on plaintext; never raise `dp1.MaxInflatedInlineBytes` past status/player bounds.
- **`statusform`:** one definition in two pinned places (`statusform.Summary`, `status.SummaryForm`, `TestSummaryForm_MatchesStatusformSummary`). Chosen per controller at seal time only (never plaintext; separate JWE 4/3 vs JWS-in-JWE 16/9 bounds). `ItemsDigest`/`ItemIdsDigest` are cross-client contracts (`items-digest-vectors.json`). `checkStatus` full form keeps sources; `getPlaylistItems` and summary members blank them.

## Verification

```sh
gofmt -s -w <changed-go-files>
go test ./...
go vet ./...
golangci-lint run --new-from-rev=HEAD~1 ./...
```

- Touching `relayer`, `relaywire`, or `controlgate`: also run `go test -race ./relayer ./relaywire ./controlgate`.
- Portal template/CSS changes: inspect with `go run ./cmd/portal-demo` (from a phone on the LAN if mobile layout changed).
- `control` conformance vectors: regenerate with `go run ./control/cmd/genfixtures`.
