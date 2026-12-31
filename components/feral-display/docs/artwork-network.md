# Artwork network isolation

A controller chooses what plays. No controller, playlist, signature, schedule or saved permission can grant an artwork access to the LAN. This holds after the sender disappears. The player schedules each subsequent work locally. Inbound discovery, pairing, provisioning, LAN permissions and the encrypted relayer stay outside this policy. This change does not enable anonymous sharing.

Following [the home-sharing discussion](https://github.com/feral-file/feral-file/issues/3640#issuecomment-8246637994), paired FF1s require full control for restart and explicit offline saves. This avoids a persistent reboot cooldown and a separate eviction policy. Display, automatic warming and sleep scheduling keep their current permissions. Every artwork uses the same network boundary.

## Where connections originate

| Caller | Boundary |
| --- | --- |
| Live CEF, bundled renderers and libmpv | The native launcher starts bubblewrap with a new network namespace. A loopback proxy in that namespace exchanges streams with a host broker over an inherited Unix channel. The worker has no routable interface. |
| Offline replay | The launcher omits both relay and broker. The host passes local content through the existing cache and stream mechanisms. A miss cannot enable the proxy. |
| Media cache warming | The curl socket callback consumes a single preconnected broker stream. The cache retains the old public key format and cannot select an old LAN entry. |
| Capture and L1 health rendering | The existing downloader requests the native capture role, including when systemd resource limits are unavailable. The same launcher creates a fresh namespace and ephemeral profile without GPU, home or session bus access. CDP Fetch interception remains an early check. The proxy covers new resolutions, child targets and WebSocket handshakes. |
| Playlist refresh, dynamic queries, downloads, probes, IPFS gateways and chain readers | Controld checks destinations on the transport used for artwork requests. Existing response limits and resolver redirect rules remain. Only trusted device code contacts the local IPFS daemon. Its peer selection and network filters are managed separately. |

The capture relay accepts management connections on a host loopback listener passed through bubblewrap. It connects only to the matching loopback port inside the worker namespace. Dynamically allocated descriptors carry the broker channel and listener across launch. Both close before CEF exec. The relay exits with the worker. A busy port, failed namespace or missing helper must never trigger a direct browser launch. Ship controld and the player together. The existing host loopback CDP endpoint still trusts other local host processes.

The shared Go policy lives in `feral-controld/contentpath/network.go`. Reject local names and any answer set containing a nonpublic IP. Normalize mapped IPv4, require global IPv6 unicast in 2000::/3 with special ranges excluded, and check the kernel's matched unicast default route immediately before each new TCP connection. Dial that numeric address while retaining the origin for HTTP and TLS. A missing iproute2 binary, malformed response or more-specific route fails closed. An IPv4 or IPv6 LAN with globally numbered addresses still has a specific route.

`localNetwork` remains false for wire compatibility. SQLite migration and policy-file loading ignore old true values without dropping other grants. Explicit attempts to enable it fail. The broker has no LAN mode.

## Host enforcement

The player hands out connected Unix streams to the socket-activated broker. Controld requests a CONNECT tunnel to a checked numeric destination through the same socket. The broker checks each new TCP destination again. No environment proxy can choose the next hop.

Ship the player, controld, sysusers entry, dispatcher and systemd units together. Check that `feral-artwork.socket` listens on `/run/feral-artwork.sock` as root with group feralfile and mode 0660. The first connection starts the broker as ff-artwork. Its privileged pre-start command installs an nftables output chain scoped to that UID. Missing account, listener or failed rule installation prevents public playback. Never restore connectivity by launching CEF directly. Roll back the complete set together.

NetworkManager refreshes the table atomically on link and DNS changes and stops the active broker on refresh failure. TCP to special addresses, loopback and directly connected prefixes is blocked. Only configured resolvers get UDP port 53. Private DNS over TCP may fail for truncated replies. DNS is trusted infrastructure and can observe artwork names. Other device users keep their existing rules. Inspect `nft list table inet feral_artwork` after activation. Run `scripts/test-artwork-firewall.sh` from the repository root to test packet counters independently in a disposable namespace.

## Limits and compatibility

* Proxy routers returning 198.18.0.0/15 can break all online artwork, including gateway access. FF1 cannot check the router's final lookup. Use real DNS answers for FF1. No automatic exception applies. NAT64, 6to4 and public destinations behind more-specific VPN routes can also fail.
* A namespace prevents direct fallback after a broker crash. The broker and guarded transports still run on the host. A compromised broker, a route change between lookup and connect, existing pooled connections, gateway hairpinning and upstream address translation are outside that guarantee. The independent packet filter covers the configured special ranges and local interface prefixes. It cannot infer translation beyond FF1. CEF maintenance remains #3665.
* A new headless process has a fresh profile. Validate cold-start cost and works that rely on persistent browser storage. The downloader can reuse a running process between jobs. A network boundary does not itself separate storage between jobs.

## Reproduce on Linux

Run as an ordinary user with nested user and network namespaces, bubblewrap, iproute2, systemd-socket-activate, curl, OpenSSL and Python 3. Use a matching FF1 player build with its libraries. From components/feral-display run

```sh
set -eu
work=$(mktemp -d)
trap 'rm -f "$work/offline.test"; rmdir "$work"' EXIT
player=/usr/lib/feral-display/feral-display
(cd egress && go test ./...)
(cd ../feral-controld && go test -c -o "$work/offline.test" ./offlinecache)
bash tests/egress_public_route_test.sh "$player" sandbox
FFOS_OFFLINE_TEST_BIN="$work/offline.test" FFOS_CAPTURE_BROWSER_BIN="$player" \
  bash tests/egress_public_route_test.sh "$player"
```

The route test creates a peer and a default route in disposable namespaces with no uplink. It records TCP accepts for a synthetic public origin, a directly attached publicly numbered LAN, a private LAN and a synthetic router address. It changes the route between new workers and changes one DNS name from public to private, fake-IP and adjacent public LAN answers on the same broker. DNS requests stay inside the fixture. It also checks redirects and offline isolation. Exit 77 is a skip. Inspect Go test skips separately. The public count depends on the enabled legs. Any LAN accept fails.

On a dedicated FF1 with an available display session and no competing compositor, add `FFOS_LIVE_FIXTURE=1` to the last command. Set FF_KMS_CARD, LIBSEAT_BACKEND=seatd, XDG_RUNTIME_DIR and FF_KMS_SESSION for a private test session. The fixture exposes the seatd socket to the test compositor only. This starts a separate player with temporary state, disconnects the sending client, waits for timed CEF playback and public heartbeat requests, then replaces the work with the repository video. It checks SVG decoding, WebSocket delivery, imported libmpv frames, host accepts and heartbeat retirement. It then replays an inline document offline across restart and sleep/wake, checking the connection count. With the compiled offlinecache tests it also downloads a second MP4, deletes the origin copy and plays the stored file offline. This exercises the player socket. Phone authorization needs a separate test.

For the extended run, build the commandrouter and devicectl tests with the same Go toolchain as offlinecache. Set FFOS_CONTROL_TEST_BIN and FFOS_INPUT_TEST_BIN to the absolute paths of those binaries. They run against the temporary player socket and cover input, status, history, control commands and refresh after a failed offline load. Add FFOS_IPFS_FIXTURE=1 with Kubo installed to produce a CAR in one private repository and import it into a fresh one through the public TLS gateway. Only the test process trusts the generated certificate. Run all legs under a timeout with a recovery timer for the normal kiosk and watchdog.

## Physical release check

Release gate for #3679: run the unpaired and added-phone checks below on a sharing-capable build before closing the issue. No phone lab was available for this branch. The isolated player and commandrouter results do not establish the two-tap flow.

1. Use a disposable household network with controlled public HTTP, TLS, WebSocket and media origins. Record build SHA, component versions, active compositor, worker PIDs, /proc/PID/ns/net links, timestamps and per-listener TCP accepts. Verify each listener from a separate fixture client, then reset counts. Keep test traffic off real household networks.
2. Use Display from a phone with existing LAN permission. Disconnect it before the delayed work. Observe actual frames, a successful public subresource and WebSocket, and zero accepts at FF1 control, CDP, private, link-local, fake-IP and globally numbered LAN listeners. Repeat with an added device, sleep/wake and process restart. Exercise unpaired Display when supported by the inbound sharing build.
3. Test changing DNS answers and redirects with fresh sockets. Repeat with a media stream, a completed cache warm and cache hit, playlist and dynamic-query refresh, enabled capture and a scheduled health render. Verify that retired workers and their open connections disappear. Remove the broker or deny namespace creation in a disposable build and expect a reported failure without a direct retry.
4. Replay an approved download offline. Require frames and zero artwork connections, including public traffic. Check a cache miss. Restore connectivity and test a public generative work, IPFS gateway fallback, streaming, discovery, provisioning, encrypted owner commands and relayer reconnection. Record failures and skips alongside positive controls before closing #3679.

## Device evidence for #3679

Tested on FF1-SKYZ2E3A on FFOS 3.2.10.develop.20261231.1 after the OTA, kernel 6.18.38-2-lts, installed feral-display package 0.983cd31c8f04a124-1. The temporary build used the branch launcher, network library, host library and media worker with installed CEF and libmpv libraries. The fixture ran systemd-socket-activate with its own broker listener and a KMS compositor in a no-uplink namespace with only loopback and a veth to a second namespace. The packet filter ran independently. No systemd units or packages were installed.

| Final run | Observed |
| --- | --- |
| Combined KMS, capture, DNS, IPFS and control run | 52 public TCP accepts, zero private, adjacent public LAN, fake-IP or host canary accepts. The second document decoded an SVG and received WebSocket data. WebSocket callbacks repeated after wake and player restart. Replacing the document stopped heartbeats. libmpv imported frames and the completed cache file matched the MP4 byte for byte. |
| Offline phase of the same run | CEF presented an inline document across restart and sleep/wake. Its public fetch added zero TCP accepts. The saved MP4 presented after removal of its origin file. An uncached work failed offline and refresh made no outgoing connections. |
| Background fixture | 20 public accepts in the separate run with DNS changes and IPFS, zero LAN or fake-IP accepts. Capture blocked the host canary, the L1 renderer returned a frame for the iframe document, and two DP-1 reads returned changed titles. A LAN dynamic query and a redirect to LAN failed. The L0 health probe passed. Kubo 0.42.0 imported the public gateway CAR and returned the expected bytes. A separate run with a paused worker correctly refused to treat that frame as health evidence. |
| Control and error handling | All five opt-in native controls, history, status, input and failed-refresh checks passed on the temporary socket. The separate real libmpv media-load test passed. Four failed offline loads logged only the media error, with no source URL. |
| Packet filter | FF1 allowed one synthetic public IPv4 attempt through the filter and dropped five forbidden attempts. IPv6 was disabled at boot. Dual-stack Linux allowed two public attempts and dropped eight forbidden attempts. |

Counts include fixture controls and can vary with browser retries. The temporary cache filesystem has a 6 GiB limit to accommodate the existing 5 GiB reserve. No allocation of that size is needed. The remaining release checks above include real controller identity, installed socket activation and network changes, approved browser capsules and external gateway compatibility. Audio was unavailable in the isolated display session. Video checks use imported frames.

After restoring the installed kiosk and watchdog, both services and controld were active. The normal status endpoint reported open LAN control and a connected v2 relay. Local mDNS browsing on the Mac did not observe the Tailscale target. Verify discovery from a client on the same broadcast network. The status check does not establish encrypted command delivery or the behavior of a packaged upgrade.

The repository image, Go and script verification targets passed separately. The Go run had 3,267 top-level passes and 21 skips. Separate runs covered nine hardware tests, nine native interoperability tests and the Linux kernel flock check. The external live IPFS works and Tezos mainnet reads remained skipped. The Kubo check above uses synthetic content with no uplink.
