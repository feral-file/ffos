# FF1 atomic display output

The kiosk opens the primary DRM node for the first connected physical
display through seatd. CEF still connects to a private Wayland server.
The launcher uses the saved orientation, defaulting to normal. The KMS
planes apply the rotation once. A changed transform, disconnected sink
or changed EDID reopens the display through systemd. Explicit lab launches
without FF_KMS_ROTATION retain the wide-panel portrait convention.
The default requires a native progressive 60 Hz mode.

The user service owns a private %t/ff-kms runtime directory. The first
completed page flip publishes output (physical width, height, degrees,
millihertz) for metrics and capture. A single capture worker holds the
displayed leases, reads the planes in a separate EGL context and sends
a flattened logical RGBA snapshot by memfd to controld. The host thread
retires the leases after the worker finishes. Authorization, setup QR
protection, image bounds, scaling and PNG encoding stay in controld.

## Binary boundary

Build on Linux with the component Dockerfile and tools/build-ff1.sh.
For a disconnected build, populate vendor from dependencies.json excluding
CEF and pass FF_CEF_ARCHIVE as the path of the maintenance release asset.
For this revision the archive was downloaded with

```sh
gh release download cef-158.0.7-p1 -R feral-file/ff-display-cef -D /tmp/pin
(cd /tmp/pin && sha256sum -c SHA256SUMS)
export FF_CEF_ARCHIVE=$(echo /tmp/pin/*.tar.xz)
sh tools/build-ff1.sh
```

The build hashes the archive, recreates the SDK directory, strips the
installed library and compares it with an independently extracted and
stripped library. Release changes require updating maintenance/cef-ff1.json
and reviewing the release patch manifest. The compositor uses public
Wayland, EGL, libseat, libinput and DRM APIs only. A capsule's provenance
never changes the device engine. Keep the existing bwrap, browser flags,
per-occurrence socket, network broker and verified offline capture path.

## Frame contract

The private wlroots backend opens the render node paired with the KMS card.
No wlroots DRM backend starts. The custom wlr_output carries scene state
and presentation feedback per isolated client. A native single drawable
may supply its own DMA-BUF. A scene with extra visible content, a crop,
a transform mismatch or unsupported color conversion requires wlroots
rendering. A full opaque scene result may itself scan out directly.
Host transitions and unsupported plane states use GLES into the owner's
GBM window. A complex scene plus a host effect can still cost two passes.
The title and pointer can use an ARGB overlay on compatible direct frames.

## Buffer lifetime

The host caches up to eight framebuffer imports. A pinned descriptor keeps
the allocation identity stable. A separate lease keeps the client from
rewriting pixels while the GPU or the display controller reads them.

The KMS EGL window draws pixel-aligned textured rectangles. Select the
ARGB8888 configuration with the fewest samples, then the least depth and
stencil storage. Selecting the last match on Rembrandt can allocate two
extra attachments totaling 606 MiB at 3840×2160. This choice applies only
to host composition. The client owns all artwork render targets.

* With a primary input fence, a timeline-capable renderer and syncobj
  support, the private server offers linux-drm-syncobj-v1 automatically.
  For a negotiated use, export the acquire point before finishing the
  transient output state. Observe successful completion before admission
  and pass the fence to KMS on direct scanout. Other clients use implicit
  DMA-BUF readiness, rechecked when the output slot opens.
* A frame callback permits more production. The browser can have two
  outstanding scenes in addition to the displayed buffer. Reserve a ready
  predecessor across a short burst. Prefer a ready successor under sustained
  oversupply, stale work or interaction. Superseded uses receive discard
  feedback. There is at most one immutable hardware flip outstanding.
* Check each implicit writer, including a separate UI plane, before the
  real commit. Poll only the blocked descriptor. Allow ten seconds for
  GPU work and transient atomic retries, then start a separate three-second
  flip deadline at successful submission. The host logs the failed stage.
  A written browser layout probe can exclude at most ten seconds of
  observed graphics backpressure. The five-second pipe write budget is
  unchanged. A ready fence never substitutes for a probe reply or a flip.
* A successful ioctl does not retire the old page. Hardware flip events
  drive presentation feedback. A UI-only change keeps the artwork lease.
  Ordered release points prevent later discards from releasing older uses.
  An imported texture holds its lease through the last GPU read. A fallback
  copy holds its source separately through its GPU fence.
* The isolated libmpv worker leases three slots. Submission opens admission,
  release permits reuse, and a matching worker and frame receipt reports a
  swap. Frame numbers alone can repeat after a worker restart.

## Timing

The default is native 60 Hz. `FF_FIXED_MHZ` selects a supported progressive
mode by pixel clock and totals within 5 mHz, including fractional rates.
It takes precedence over `FF_VRR=1`. Variable refresh requires the driver
capability, CRTC property, valid range and suitable source cadence. Set
`FF_VRR_RANGE` to the active link range reported by the driver. Without this value the output stays fixed.
For example, `40-60` intersects the EDID range with those limits. A generic
EDID range alone never enables VRR. Confirm variable intervals with
hardware timestamps. The owner returns to fixed refresh on idle and
restores the original property when disabling the output.

The host watches DRM, seat, input, control, browser and worker descriptors.
An absolute timer handles preparation and retries. A 50 ms service bound
covers lifecycle and UI expiration. For libmpv 0.42.0 the host maps valid
nanosecond targets to the monotonic clock and schedules a reachable
retrace. Recheck target units when upgrading libmpv.

## Qualification and rollback

Run the core suite, then the Linux build above. The optional
`cmake --build build-ff1/build --target kms-pattern` builds a hardware
test outside the installed runtime. Use only with exclusive display
access. It exercises overlay rejection, late readiness and real flips.
`FF_KMS_TRACE=1` enables per-frame diagnostics. Confirm the primary
buffer identity, explicit acquire when negotiated, and the flip
sequence separately from UI changes. Leave tracing off during playback.

The launcher marks an atomic attempt until its first flip. If startup
fails, the automatic systemd retry sees the marker and selects Cage for
recovery. An explicit stop followed by a start clears the runtime directory.
For a manual rollback set FF_DISPLAY_BACKEND=cage in the user service
environment and restart chromium-kiosk. Clear that override before the
next atomic launch. Check the active backend, display geometry, screenshot,
watchdog and advancing playback after changing the backend.
