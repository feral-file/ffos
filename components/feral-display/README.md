# feral-display

`feral-display` is the FF1 display component, pacman package, and installed executable. Its C++ host owns atomic KMS by default, receives signed DP-1 playback plans from `feral-controld` over its private Unix socket, and owns scheduling, SQLite state, labels, device panels, cursor routing, and worker recovery.

| Artwork | Worker |
|---|---|
| Raster image (including animated GIF and AVIF) | Sandboxed libmpv worker, native GL presentation |
| Direct video and audio | libmpv with FFmpeg (VA-API when supported, software decode otherwise) |
| SVG, website, and software artwork | CEF Views, original document URL |
| glTF and GLB | CEF Views with bundled model-viewer |

GitHub Actions builds the FF1 CEF archive with `tools/build-ff1.sh`; the CEF version and SHA-256 are pinned in `maintenance/cef-ff1.json` (see [docs/ENGINE.md](docs/ENGINE.md)).

See [Artwork network isolation](docs/artwork-network.md) for the worker boundary, router compatibility and FF1 verification procedure.

## Build and verify the core locally

Requires CMake 3.24+, C++20, and SQLite development headers. `fetch-dependencies.py` verifies every archive SHA-256.

```sh
python3 tools/fetch-dependencies.py --core-only
cmake -S . -B build-core -DCMAKE_BUILD_TYPE=Debug
cmake --build build-core -j 3
ctest --test-dir build-core --output-on-failure
```

The core executable has no display backend (protocol/state tests only) and must never be installed as the production presentation service.

## Tune artwork memory limits on FF1

The native player reads [config/artwork-memory.json](config/artwork-memory.json) when each non-decorative CEF artwork starts. Each CEF browser runs with a separate `feral-display --artwork-watchdog` child; confirmed memory breaches skip retries, show a 5-second notice, and advance an active playlist (or hold on a single work). Device-level host recovery remains owned independently by [feral-watchdog](../feral-watchdog/README.md).

To tune one device without a rebuild or restart, copy the packaged file into the player state directory, edit it, and refresh the artwork (already-playing browsers keep their policy; `global-policy.json` is separate):

```sh
policy="$HOME/.state/player/artwork-memory.json"
test -e "$policy" || cp /usr/share/feral-display/artwork-memory.json "$policy"
```

| Field | Default | Allowed range | Meaning |
|---|---:|---|---|
| `maxPssMiB` | 4096 | 1–65536 | Proportional resident RAM of the artwork process tree |
| `maxResidentGttMiB` | 3072 | 1–65536 | GPU shared memory across its AMDGPU clients |
| `sampleIntervalMs` | 500 | 100–10000 | Wait between samples, off the frame loop |
| `consecutiveSamples` | 2 | 1–20 | Consecutive valid samples at or above the same limit |

Provide a complete JSON object with positive integers. A missing or invalid override falls back to the packaged file; remove the override to restore packaged defaults. An unreadable package with no valid override disables the check and logs why.

## Measure one browser (`artwork-memory`)

The core build includes a read-only diagnostic (excluded from the installed player). Run as the player user with the native host PID and the artwork's `browserPid` from CEF media status (an optional third argument replays a captured procfs tree):

```sh
build-core/artwork-memory "$host_pid" "$browser_pid"
```

Each run prints one JSON sample (`pssBytes`, `residentGttBytes`, `residentVramBytes` summed once per PCI device + DRM client ID). Keep occurrence ID, `browserPid`, and `startTicks` together across retries/transitions; discard failed samples (mismatched parent or unreadable process) and re-read `browserPid`. Reading `smaps_rollup` and fds belongs off the frame loop.

## Isolated device test

Use a fresh state directory and a `0700` socket directory owned by the runtime UID:

```sh
AMD_DEBUG=nodcc SDL_VIDEODRIVER=wayland \
  /path/to/stage/usr/lib/feral-display/feral-display \
  --state-dir=/home/feralfile/.state/native-test \
  --socket=/run/user/1000/ff-native-test/player.sock \
  --renderer-dir=/path/to/stage/usr/share/feral-display/renderers \
  --diagnostic-presentation-timing=/tmp/native-presentation.json
```

Inspect state with:

```sh
python3 tools/playerctl.py --socket /run/user/1000/ff-native-test/player.sock state.get
```

Operational notes:
- Normal playback opens no debugging TCP port. `--diagnostic-engine-debugger` is for operator sessions only (writes an ephemeral loopback port to the occurrence's `DevToolsActivePort`).
- `--diagnostic-presentation-timing=/absolute/path.json` writes bounded compositor timestamp samples on graceful shutdown (compositor observations, not physical panel attestations).
- For systemd tests, use `KillMode=mixed` with a bounded stop timeout and unset `DBUS_SESSION_BUS_ADDRESS` in the child environment so Chromium cannot escape into an uncapped app scope.
- `tools/device-media-check.py` intentionally kills/stops decoder children and requires the fixture server and an isolated runtime; never run it against an exhibition wall.

## FF1 runtime packaging and qualification check

The **Build feral-display** workflow emits `feral-display-linux-x86_64` with the runtime archive and `SHA256SUMS`; extracting preserves `engine/chrome_sandbox` (`root:root`, mode `4755`) and hard-linked engine files.

CEF is pinned in `maintenance/cef-ff1.json`; FFmpeg, mpv, wlroots, and SDK archives are pinned in `dependencies.json`. Before qualifying a device image, verify the installed device packages against `ffos-worker-packages.lock` from `/usr/share/feral-display`:

```sh
pacman -Q $(awk '{print $1}' ffos-worker-packages.lock) | diff -u ffos-worker-packages.lock -
```

### Live offline capture and HTTP errors

A failed navigation still fails the work. When the document loads but a
subrequest returns an HTTP error, the live observer includes its status in
the bounded resource list. Controld keeps the document and other usable
responses, reports partial coverage, and skips refetching the error.
A work that requires a live API or blockchain RPC can still use its own
offline fallback. Partial coverage does not promise identical playback.

For an anonymous GET that FF1 refetches at the original URL, replay also
accepts `Vary: Origin` when the server explicitly declares public caching
and wildcard CORS. The original response fields remain intact. Cookie,
authorization, origin-specific and private variants remain unsupported.
The online freshness rules and imported capsule checks are unchanged.
