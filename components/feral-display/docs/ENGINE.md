# Engine ownership and update procedure

## FF1 runtime

The FF1 player uses a windowed CEF Views worker for SVG, web, software artwork, and bundled glTF/GLB. Standalone raster images, video, and audio use the separate libmpv/FFmpeg worker (`../README.md`); updates must not silently move direct media back into browser playback.

[maintenance/cef-ff1.json](../maintenance/cef-ff1.json) pins the Linux x86-64 CEF archive and SHA-256 consumed by [tools/build-ff1.sh](../tools/build-ff1.sh), from [Feral File CEF 158.0.7-p1](https://github.com/feral-file/ff-display-cef/releases/tag/cef-158.0.7-p1): CEF 158.0.7 on Chromium 158.0.8127.108 with CVE-2026-155242 backported (VA-API + proprietary codecs enabled). Version strings match unpatched `cef-158.0.7`; URL, SHA-256, and SDK `chromium-patches.txt` distinguish them.

Before production distribution (including any in-house build), confirm compliance with Canon's display-path licensing rule, audit notices/source availability, and verify H.264/AAC patent coverage for the finished device and updates.

## Engine constraints

| Constraint | Purpose | Removal / retirement test |
|---|---|---|
| `AMD_DEBUG=nodcc` | Workaround for [CEF #4354](https://github.com/chromiumembedded/cef/issues/4354) on FF1 AMD hardware. | Compare with/without on holz, Living Code, GLB, and media; check GPU resets, memory, physical output. |
| `--use-angle=vulkan` (default) | ANGLE GL drops p5 WebGL lines on FF1 AMD; Vulkan passes sketch + media/image/GLB/Grit regressions. | Recheck both backends against unmodified sketch and full portfolio on engine/driver updates. |
| `NO_STACK_PROTECTOR` on process entry | CEF zygote alters stack canary ([CEF #3912](https://github.com/chromiumembedded/cef/issues/3912)). | Build with package hardening flags and exercise renderer forks/restarts. |
| WebGL 8192 cap (`include/ff/webgl_texture_ceiling.hpp`) | FF1 AMD reports `MAX_TEXTURE_SIZE` 16384 with 512 MiB VRAM; shadow maps sized to 16384 OOM ANGLE Vulkan and restart GPU. Clamps texture/renderbuffer/cube-map in artwork docs + OOPIFs (not workers/WebGPU). | Display `ethereum:0xC1739be27821FA207Ba62a52d31B851013e2Cb7F:63` for 60 s with script removed; retire if `chromium.log` has no `GL_OUT_OF_MEMORY` (`tests/webgl_texture_ceiling_test.mjs`). |
| WebGL video upload staging (`include/ff/webgl_video_upload.hpp`) | Chromium 156/158 fail to import VA-API frames into ANGLE Vulkan on FF1; hardware-mode docs stage 6-arg RGBA u8 `texImage2D` video uploads via a reusable 2D canvas per video (skipped if WebGL color conversion is disabled). | Test Hollow Ocean and Generic Mannequin Gets Flayed with fresh state and script removed; retire when one click renders two moving loops with VA-API, no GL import errors, and same browser PID. |
| WebGPU `Vulkan,VulkanFromANGLE` (no Vulkan presentation surface) | ANGLE Vulkan alone gave black WebGPU canvas (`SharedImageBackingFactory` missing on holz); enabling `Vulkan,VulkanFromANGLE` with presentation disabled (host owns Wayland surface) restores geometry. | Recheck WebGL, WebGPU, image, and media paths on each engine/driver update. |
| Per-context bundled scheme factory | Global registration did not serve independent request contexts. | Verify image and plain/Draco/KTX2 GLB load under fresh contexts and artist contexts cannot navigate to bundled renderer. |

No local Chromium patch is applied in this repo. Any future patch goes in `patches/cef/<base-version>/` with upstream base/issue, diff, rationale, regression fixture, and retirement condition, checked via `git apply --check` against the pinned source.

## FF1 CEF update sequence

1. Record old source bundle hash, engine pin, installed package hashes, isolated-state backup, device baseline, and per-work results.
2. Select and record upstream CEF/Chromium revisions, build recipe, codec flags, and archive SHA-256; verify archive before extraction.
3. Review upstream security/API changes, retest every constraint above, update `maintenance/cef-ff1.json` and affected locks, and verify decoder selection separately from graphics/composition.
4. Build source bundle and pacman package in the pinned FFOS environment; run core, protocol/schema, Go/C++ interop, migration, media IPC, and decode tests; retain `.BUILDINFO`, source manifest, build log, and packages; compare two clean builds before claiming reproducibility.
5. Install on an authorized FF1 without activating production units; run media/input/recovery/model tests, holz, Living Code, cached-resource/worker cases, browser/GPU failures, cold restart, and an overnight run; compare pacing, drops, memory, and physical output.
6. Update evidence/patch manifest, run fresh-context review, and prepare the full-image release declaration (promotion/publishing stays human-operated per root `AGENTS.md`). Keep old package, runtime, and pre-cutover state export for rollback.

## Diagnostics and licenses

Minimal upstream CEF archives reference absent DWO objects, so `makepkg` debug packages do not guarantee complete CEF symbols; obtain matching symbols from a reproducible source build and record build IDs with crash reports. Bundled CEF, model-viewer/Draco/Basis, FFmpeg LGPL, libmpv LGPL, libplacebo, and JSON notices install with the runtime; system dependencies still require a distribution license and source-offer audit.
