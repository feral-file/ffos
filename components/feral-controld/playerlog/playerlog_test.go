package playerlog

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Lines sampled from a lab FF1's ~/.logs/chromium.log (image 0.3652.2).
func TestClassify(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		line, label, level string
	}{
		{`[2:87:1214/051305.955112:ERROR:content/browser/renderer_host/render_process_host_impl.cc:5100] Terminating render process`, labelCEFContent, levelError},
		{`[2:2:1214/131620.066692:ERROR:ui/events/platform/wayland/wayland_event_watcher.cc:358] Fatal Wayland communication error: Broken pipe.`, labelCEFUI, levelError},
		{`[9:9:1214/131620.066692:WARNING:gpu/command_buffer/service/x.cc:1] x`, labelCEFGPU, levelWarn},
		{`[9:9:1214/131620.066692:ERROR:third_party/blink/x.cc:1] x`, labelCEF, levelError},
		{`[9:9:1214/131620.066692:INFO:CONSOLE(12)] "secret https://example.com/?t=1", source: https://example.com/a.js (12)`, labelArtworkConsole, levelInfo},
		{`00:11:56.439 [ERROR] [backend/drm/drm.c:1385] connector HDMI-A-1: Failed to disable CRTC 80`, labelCompositor, levelError},
		{`00:00:02.000 [ERROR] [backend/drm/atomic.c:80] connector HDMI-A-1: Atomic commit failed: Device or resource busy`, labelCompositor, levelError},
		{`00:00:00.020 [ERROR] [EGL] command: eglCreateImageKHR, error: EGL_BAD_MATCH (0x3009), message: "x"`, labelCompositor, levelError},
		{"cage: backend/backend.c:51: wlr_backend_finish: Assertion `wl_list_empty(&backend->events.new_input.listener_list)' failed.", labelCompositor, levelWarn},
		{"cage: output.c:10: other: Assertion failed.", labelCompositor, levelFatal},
		{`2026/12/14 13:42:00 http: proxy error: no permitted route`, labelEgress, levelInfo},
		{`2026/12/14 13:42:02 broken pipe`, labelEgress, levelFatal},
		{`2026/12/14 13:42:02 missing mode`, labelEgress, levelFatal},
		{`Native player readiness timed out; watchdog owns recovery`, labelKiosk, levelError},
		{`Cannot resolve feral-display executable: No such file or directory`, labelHost, levelFatal},
		{`A private browser profile is required`, labelHost, levelFatal},
		{`2026-12-14 13:02:19 [INFO] Display connected, starting kiosk`, labelKiosk, levelInfo},
		{`media curl: HTTP error 404`, labelMedia, levelWarn},
		{`media stream: Failed to open https://example.com/x.png.`, labelMedia, levelWarn},
		{`media worker: decoder lost`, labelMedia, levelError},
		{`media raster: 4096x4096 before GPU upload: lanczos`, labelMedia, levelInfo},
		{`Artwork 703e19b5-bd47-4bbf-ba65-bad369377f52: p5 setup incomplete with negative preload count and zero draws`, labelBrowser, levelWarn},
		{`Artwork sandbox: cannot enter namespace`, labelSandbox, levelError},
		{`input: Unsupported USB HID keyboard usage`, labelInput, levelWarn},
		{`presentation driver=wayland renderer=AMD Radeon Graphics size=3840x2160`, labelPresentation, levelInfo},
		{`feral-display: Cannot open state`, labelHost, levelFatal},
		{`ERROR: Wayland display connection closed by server (fatal)`, labelHost, levelWarn},
	} {
		label, level, ok := classify(tt.line)
		require.True(t, ok, tt.line)
		assert.Equal(t, tt.label, label, tt.line)
		assert.Equal(t, tt.level, level, tt.line)
	}
}

func TestClassifyDropsNoiseAndUnknown(t *testing.T) {
	t.Parallel()
	for _, line := range []string{
		``,
		`   `,
		`[2:37:1218/133944.392723:ERROR:dbus/bus.cc:405] Failed to connect to the bus: Could not parse server address`,
		`[2:2:1218/133944.434968:ERROR:dbus/object_proxy.cc:572] Failed to call method: org.freedesktop.DBus.NameHasOwner`,
		`[57:57:1218/133944.246064:ERROR:ui/ozone/platform/wayland/gpu/wayland_surface_factory.cc:248] '--ozone-platform=wayland' is not compatible with Vulkan.`,
		`[9:9:1214/131620.066692:VERBOSE1:content/x.cc:1] x`,
		`00:00:00.005 [DEBUG] [backend/drm/drm.c:312] x`,
		`00:00:00.005 [INFO] [backend/drm/drm.c:312] Found 4 DRM CRTCs`,
		`01:06:32.118 [ERROR] [EGL] command: eglSwapInterval, error: EGL_BAD_CONTEXT (0x3006), message: "eglSwapInterval"`,
		`00:00:01.689 [ERROR] [types/wlr_linux_dmabuf_v1.c:1130] Failed to get backend DRM FD`,
		`Fontconfig error: No writable cache directories`,
		"\t/var/cache/fontconfig",
		`Failed to load plugin: 'libgtk-3.so.0: cannot open shared object file'`,
		`Player health check failed: [Errno 2] No such file or directory`,
		`Player health check failed: [Errno 111] Connection refused`,
		`2026/12/14 13:42:00 http: proxy error: non-public address`,
		`[2:87:1214/051305.955112:ERROR:content/browser/devtools/devtools_pipe_handler.cc:188] Connection terminated while reading from pipe`,
		`https://example.com/?token=x`,
	} {
		_, _, ok := classify(line)
		assert.False(t, ok, "%q should not stream", line)
	}
}

type record struct{ level, message string }

type fakeSink struct {
	mu      sync.Mutex
	records []record
}

func (s *fakeSink) Emit(_ time.Time, level, message string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records = append(s.records, record{level, message})
}

func (s *fakeSink) take() []record {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.records
	s.records = nil
	return out
}

func appendFile(t *testing.T, path, text string) {
	t.Helper()
	f, err := os.OpenFile(filepath.Clean(path), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	_, err = f.WriteString(text)
	require.NoError(t, err)
	require.NoError(t, f.Close())
}

// newTestFollower drives steps by hand; Run's ticker is covered separately.
func newTestFollower(path string) (*Follower, *fakeSink) {
	sink := &fakeSink{}
	return NewFollower(path, sink), sink
}

func TestFollowerStartsAtEndAndReadsAppends(t *testing.T) {
	path := filepath.Join(t.TempDir(), "chromium.log")
	appendFile(t, path, "media curl: before startup\n")
	f, sink := newTestFollower(path)
	defer f.close()

	f.step()
	assert.Empty(t, sink.take(), "history is not replayed")

	appendFile(t, path, "media curl: HTTP error 404\ninput: half")
	f.step()
	assert.Equal(t, []record{{levelWarn, labelMedia}}, sink.take())

	appendFile(t, path, " a line\n")
	f.step()
	assert.Equal(t, []record{{levelWarn, labelInput}}, sink.take(), "a line split across polls is joined")
}

// A first open that fails (here: no read permission) must not turn into a
// replay of the whole file once the open succeeds.
func TestFollowerJoinsAtEndAfterFailedFirstOpen(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores file permissions")
	}
	path := filepath.Join(t.TempDir(), "chromium.log")
	appendFile(t, path, "media curl: before startup\n")
	require.NoError(t, os.Chmod(path, 0))
	f, sink := newTestFollower(path)
	defer f.close()
	f.step()
	require.Nil(t, f.file)

	require.NoError(t, os.Chmod(path, 0o600))
	f.step()
	assert.Empty(t, sink.take(), "history is not replayed")
	appendFile(t, path, "input: after\n")
	f.step()
	assert.Equal(t, []record{{levelWarn, labelInput}}, sink.take())
}

func TestFollowerRestartsAfterTruncation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "chromium.log")
	appendFile(t, path, strings.Repeat("Fontconfig error: x\n", 50))
	f, sink := newTestFollower(path)
	defer f.close()
	f.step()

	// log-rotation.sh: cp, then truncate -s 0; the writer keeps appending.
	require.NoError(t, os.Truncate(path, 0))
	appendFile(t, path, "feral-display: boom\n")
	f.step()
	assert.Equal(t, []record{{levelFatal, labelHost}}, sink.take())
}

func TestFollowerReadsReplacementFromStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "chromium.log")
	appendFile(t, path, "old\n")
	f, sink := newTestFollower(path)
	defer f.close()
	f.step()

	require.NoError(t, os.Remove(path))
	f.step()
	assert.Nil(t, f.file, "a missing file is let go")
	appendFile(t, path, "input: one\n")
	f.step()
	assert.Equal(t, []record{{levelWarn, labelInput}}, sink.take())

	next := path + ".new"
	appendFile(t, next, "media worker: two\n")
	require.NoError(t, os.Rename(next, path))
	f.step()
	assert.Equal(t, []record{{levelError, labelMedia}}, sink.take())
}

func TestFollowerBoundsLinesAndBacklog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "chromium.log")
	appendFile(t, path, "")
	f, sink := newTestFollower(path)
	defer f.close()
	f.step()

	appendFile(t, path, "media curl: "+strings.Repeat("x", 3*maxLine)+"\ninput: next\n")
	f.step()
	assert.Equal(t, []record{{levelWarn, labelMedia}, {levelWarn, labelInput}}, sink.take())
	assert.LessOrEqual(t, cap(f.partial), 2*maxLine)

	appendFile(t, path, strings.Repeat("input: storm\n", maxBacklog/12+1))
	f.now = func() time.Time { return time.Unix(1000, 0) }
	f.step()
	assert.Empty(t, sink.take(), "a backlog past maxBacklog is skipped")
	appendFile(t, path, "input: after\n")
	f.step()
	assert.Equal(t, []record{{levelWarn, labelInput}}, sink.take())
}

func TestFollowerCapsRecordsPerLabelPerMinute(t *testing.T) {
	path := filepath.Join(t.TempDir(), "chromium.log")
	appendFile(t, path, "")
	f, sink := newTestFollower(path)
	defer f.close()
	clock := time.Unix(0, 0)
	f.now = func() time.Time { return clock }
	f.step()

	appendFile(t, path, strings.Repeat("renderer x: warn\n", labelBudget+10)+"input: other\n")
	f.step()
	got := sink.take()
	require.Len(t, got, labelBudget+1, "one label's repeats stop at the cap, others still stream")
	assert.Equal(t, record{levelWarn, labelInput}, got[len(got)-1])

	clock = clock.Add(budgetWindow)
	appendFile(t, path, "renderer x: warn\n")
	f.step()
	assert.Len(t, sink.take(), 1, "the cap resets each window")
}

func TestFollowerRunStopsOnCancel(t *testing.T) {
	path := filepath.Join(t.TempDir(), "chromium.log")
	sink := &fakeSink{}
	f := NewFollower(path, sink)
	f.poll = 5 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { f.Run(ctx); close(done) }()
	<-f.ready
	appendFile(t, path, "input: x\n")
	require.Eventually(t, func() bool { return len(sink.take()) == 1 }, time.Second, 5*time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not return after cancel")
	}
}
