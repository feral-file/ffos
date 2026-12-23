# feral-display

`feral-display` is the FF1 display component, pacman package and installed executable. Its C++ host runs under Cage. Controld delivers signed
DP-1 playlists to the host over its Unix socket. The host owns scheduling,
SQLite state, labels, device panels, cursor routing and worker recovery.

| Artwork | Worker |
| --- | --- |
| Raster image, including animated GIF and AVIF | Sandboxed libmpv worker, native GL presentation |
| Direct video and audio | libmpv with FFmpeg, VA-API when supported, software decode otherwise |
| SVG, website and software artwork | CEF Views, original document URL |
| glTF and GLB | CEF Views with the bundled model-viewer |

An eligible fullscreen libmpv worker submits its buffers to Cage. The host
composites media during transitions and when native device UI requires it, and
always composites browser works. The
public Chromium build remains available for same-device comparisons.

GitHub Actions builds the FF1 CEF archive with `tools/build-ff1.sh`.
The FFOS package recipe accepts that archive and its tested SHA-256. The CEF
version and download hash are pinned in `maintenance/cef-ff1.json`.
See [shipping UI comparison and on-device controls](docs/PLAYER-UI-PARITY.md),
[homelab playback checks](docs/CAGE-WORKERS.md) and the
[shipping-player baseline](docs/HOMELAB-PARITY.md).

## Build the core locally

Requires CMake 3.24+, C++20 and SQLite development headers. Fetching verifies all
dependency hashes, including the Linux engine; no source archive is trusted by
its filename alone.

```sh
python3 tools/fetch-dependencies.py --without-cef
cmake -S . -B build-core -DCMAKE_BUILD_TYPE=Debug
cmake --build build-core -j 3
ctest --test-dir build-core --output-on-failure
```

The core executable has no display backend. It exists for protocol/state tests.
It must never be installed as the production presentation service.

### Tune artwork memory limits on FF1

The native player reads [artwork-memory.json](config/artwork-memory.json) when
each CEF artwork starts. To tune one device, copy the installed JSON to the
player state directory, change the numbers there and refresh the artwork.
The next browser reads the new values without a rebuild or service restart.
A browser already playing keeps its policy. This file is separate from
`global-policy.json`, which controls artwork permissions and the cache.

Run as `feralfile` on a device with the updated player. This example creates
a local copy only if none exists.

```sh
policy="$HOME/.state/player/artwork-memory.json"
test -e "$policy" || cp /usr/share/feral-display/artwork-memory.json "$policy"
```

| Field | Initial value | Meaning |
| --- | ---: | --- |
| `maxPssMiB` | 4096 | Proportional resident RAM of the artwork process tree |
| `maxResidentGttMiB` | 3072 | GPU shared memory reported by its AMDGPU clients |
| `sampleIntervalMs` | 500 | Wait between samples, off the frame loop |
| `consecutiveSamples` | 2 | Consecutive valid samples at or above the same limit |

Use a complete JSON object and positive integers. The limits accept 1–65536
MiB, the interval 100–10000 ms and the count 1–20. A missing or invalid override
uses the packaged file. Remove the override to return to packaged settings.
An unreadable package with no valid override disables the check and logs why.

The monitor samples the latest CEF artwork, excluding decorative pages,
standalone media and the player itself. It discards incomplete samples and
resets both counts. After a confirmed breach the host stops that browser,
shows a memory notice and skips the normal retry sequence. A playlist advances
after five seconds when playback is active. A single work holds the notice.
These sampled thresholds cannot prevent a GPU allocation failing between reads.
The system protections in #296 still apply.

**Calibration on 2026-12-23.** On a 7163 MiB FF1 running the 3.2.6 playback
branch with #296 applied, a 2160 × 3840 portrait run produced the following
per-browser peaks, in MiB. The five comparison works are from
[Living Code](tests/living-code.json). Each had an 18-second slot. A second
Cargo run contributed another 56 seconds of measurements.

| Artwork | PSS | Resident GTT |
| --- | ---: | ---: |
| Pre-Process | 555 | 426 |
| Network C | 599 | 668 |
| Cargo | 3338 | 479 |
| Cytographia | 699 | 366 |
| Gazers | 844 | 847 |
| Orchids #336 | 819 | 3783 |

Cargo rendered above 3 GiB of PSS. The initial 4 GiB limit leaves about
758 MiB above its observed peak. Orchids repeatedly showed 3456 MiB of GTT
during GPU errors. The 3 GiB threshold is about 86% of this device's 3582 MiB
pool. Client sums can exceed the pool when buffers are shared. Replaying these
samples through the policy flagged only Orchids. One read timed out during
its launch, so this run does not establish detection latency or a hard bound.
Recheck these values on other hardware and longer playlists before rollout.

### Measure one browser on FF1

The core build includes a read-only diagnostic that is excluded from the installed
player. Run the Linux binary as the player user, passing the native host PID and
the selected artwork's `browserPid` from its CEF media status.

```sh
build-core/artwork-memory "$host_pid" "$browser_pid"
```

Each invocation emits one JSON sample. Keep the occurrence ID, `browserPid` and
`startTicks` together when comparing samples across retries or transitions. The
sampler follows the launcher's children across sandbox sessions. It rejects a
mismatched parent or an unreadable process. Discard a failed sample and fetch
the current browser PID again. Reads are sequential, so a short-lived child may
be missed. A third argument selects a captured procfs tree for offline replay.

`pssBytes` is proportional resident RAM. `residentGttBytes` and
`residentVramBytes` sum AMDGPU counters once per PCI device and DRM client ID.
A zero client count means no GPU clients were observed. Buffers may be shared
between clients or mapped into RAM. Keep the counters separate and compare
them with device-wide usage before choosing any limit. Collection reads
`smaps_rollup` and file descriptors and belongs off the frame loop.

## Build the standalone Chromium comparison runtime

The tested native environment is recorded in `docs/evidence/homelab-packages.txt`:
FFOS 3.0.0, Linux x86-64, GCC 16.1.1, CMake 4.4.0, Meson 1.11.2 and Ninja 1.13.2.
Use the FFOS pacman snapshot `2026/07/13`. Required build packages include
`gcc go make cmake ninja meson pkgconf python-jinja nasm sdl2-compat libass
qrencode sqlite pango libdrm libglvnd wayland wayland-protocols gnutls libva libpulse lcms2 curl libdisplay-info`.
The package inventory is evidence of the tested environment, not yet a fully
reproduced clean-image toolchain lock. The FF1 CEF artifact uses the separately documented GitHub build.

```sh
python3 tools/fetch-dependencies.py --without-cef
sh tools/build-presentation.sh
export PKG_CONFIG_PATH="$PWD/build-presentation/prefix/lib/pkgconfig"
sh tools/build-ffmpeg.sh
sh tools/build-media.sh
export PKG_CONFIG_PATH="$PWD/build-media/prefix/lib/pkgconfig:$PWD/build-presentation/prefix/lib/pkgconfig"
cmake -S . -B build -G Ninja -DFF_WITH_PUBLIC=ON -DCMAKE_BUILD_TYPE=RelWithDebInfo
cmake --build build -j 3
LD_LIBRARY_PATH="$PWD/build-media/prefix/lib:$PWD/build-presentation/prefix/lib" ctest --test-dir build --output-on-failure
cmake --install build --prefix "$PWD/build-stage/usr"
```

`dependencies.json` pins wlroots,
libmpv/libplacebo/FFmpeg, viewer and build SDK archives. The private wlroots build
uses only headless/Wayland and GLES composition; it cannot take the physical DRM
output from Cage. Its ABI does not depend on a future FFOS wlroots package.
Media libraries and the browser engine stay private to this component. They do
not replace FFOS system graphics/media packages.

The browser's `engine/chrome_sandbox` is installed root:root, mode 4755 by the
pacman recipe. Chromium's sandbox remains enabled. Bubblewrap separates each
browser profile and private Wayland socket from the host's state, D-Bus and
command socket. Online browser and decoder workers reach public HTTP(S) through the artwork proxy. It requires iproute2 on the host. Offline workers have no live network.

## Isolated device test

Use a fresh state directory and a socket directory owned by the runtime UID with mode 0700.

```sh
AMD_DEBUG=nodcc SDL_VIDEODRIVER=wayland \
  /path/to/stage/usr/lib/feral-display/feral-display \
  --state-dir=/home/feralfile/.state/native-test \
  --socket=/run/user/1000/ff-native-test/player.sock \
  --renderer-dir=/path/to/stage/usr/share/feral-display/renderers \
  --diagnostic-presentation-timing=/tmp/native-presentation.json
```

The launcher's engine flags are a tested, fixed configuration, not artist input.
The AMD DCC workaround still needs retirement evidence. Use
`--diagnostic-engine-debugger` only for an operator diagnostic session: Chromium
writes its ephemeral loopback port to that occurrence's `DevToolsActivePort`.
Normal playback has no debugging TCP port. Product commands always use the
native protocol; arbitrary evaluation is not a player API.

For systemd tests, use `KillMode=mixed` and a bounded stop timeout. Remove
`DBUS_SESSION_BUS_ADDRESS` from the child environment so Chromium cannot move
itself into an uncapped app scope. Keep the existing services installed until
the coordinated migration is verified.

```sh
python3 tools/playerctl.py --socket /run/user/1000/ff-native-test/player.sock state.get
```

The destructive hardware test `tools/device-media-check.py` requires the fixture
server and an isolated runtime. It kills/stops decoder children intentionally.
It is not an ordinary controller command or a test to run against a wall that
is serving an exhibition.

Frame-pacing measurements and the exact-engine/seed comparison are documented in
[the pacing report](docs/PACING.md). `--diagnostic-presentation-timing=/absolute/path.json`
writes bounded compositor timestamp samples on graceful shutdown. Normal logs
contain aggregate timing only. These are compositor observations, not panel
photographs or artwork correctness attestations. The public launcher's Vulkan/ANGLE feature set is checked on FF1 AMD hardware;
recheck it on engine/driver updates. WebGPU qualification remains per artwork.

## FF1 runtime ownership and upgrade checks

The host, native media worker and CEF worker build from this component. The
host owns the control socket, layout, tombstone, QR and pointer, and draws
them over the artwork in its own surface. The compositor applies the physical
output transform once for every surface. Image EXIF and media orientation
metadata still apply within each artwork.

The **Build feral-display** workflow produces `feral-display-linux-x86_64`
with the runtime archive and `SHA256SUMS`. Extracting the archive preserves
the CEF sandbox helper and the hard-linked engine files.

CEF has its own FF1 archive digest. FFmpeg and mpv source digests live in
`dependencies.json`. The installed `ffos-worker-packages.lock` records the device
packages independently. Before qualifying a device image, run this from
the installed `/usr/share/feral-display` directory:

```sh
pacman -Q $(awk '{print $1}' ffos-worker-packages.lock) | diff -u ffos-worker-packages.lock -
```
