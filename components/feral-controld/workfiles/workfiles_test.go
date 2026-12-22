package workfiles

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/overlay"
	"github.com/feral-file/ffos-user/components/feral-controld/playerlink"
	"github.com/feral-file/ffos-user/components/feral-controld/setupui"
)

const testWorkKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestStoreMintLookupAndExpiry(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	store := NewStore(t.TempDir())
	store.now = func() time.Time { return now }
	store.ttl = 10 * time.Minute

	if _, err := store.Mint("../bad", "Title"); err == nil {
		t.Fatal("expected invalid work key to be rejected")
	}

	tok, err := store.Mint(testWorkKey, "Mapan Study")
	if err != nil {
		t.Fatalf("Mint failed: %v", err)
	}
	if len(tok) < 16 {
		t.Fatalf("token too short: %q", tok)
	}

	sess, ok := store.Lookup(tok)
	if !ok || sess.WorkKey != testWorkKey || sess.Title != "Mapan Study" {
		t.Fatalf("unexpected lookup result: ok=%v sess=%+v", ok, sess)
	}

	// While pinned (QR still on screen), the token never expires even hours later.
	now = now.Add(24 * time.Hour)
	if _, ok := store.Lookup(tok); !ok {
		t.Fatal("expected pinned on-screen QR token to never expire")
	}

	// Once released (hideFiles), sliding TTL governs expiry.
	store.Release(tok)
	now = now.Add(8 * time.Minute)
	if _, ok := store.Lookup(tok); !ok {
		t.Fatal("expected released token to remain valid during grace window")
	}
	now = now.Add(8 * time.Minute)
	if _, ok := store.Lookup(tok); !ok {
		t.Fatal("expected sliding TTL to keep active token alive")
	}
	now = now.Add(11 * time.Minute)
	if _, ok := store.Lookup(tok); ok {
		t.Fatal("expected idle released token to expire past TTL")
	}
}

func TestHandlerServesIndexDownloadPreviewAndBlocksTraversal(t *testing.T) {
	root := t.TempDir()
	workDir := filepath.Join(root, testWorkKey)
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "frame 01.png"), []byte("png-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "study;01.svg"), []byte("<svg></svg>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, ".tmp-hidden"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "outside.txt")
	if err := os.WriteFile(outside, []byte("outside-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(workDir, "escape.png")); err != nil {
		t.Fatal(err)
	}

	store := NewStore(root)
	tok, err := store.Mint(testWorkKey, "William Mapan")
	if err != nil {
		t.Fatal(err)
	}
	h := NewHandler(store, zap.NewNop())

	// Unknown token -> 404.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://192.168.0.50:1111/files/wrongtoken/", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown token status=%d, want 404", rec.Code)
	}

	// Missing trailing slash redirects to trailing slash.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://192.168.0.50:1111/files/"+tok, nil))
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/files/"+tok+"/" {
		t.Fatalf("redirect status=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}

	// Index lists real files, hides dotfiles and symlinks, includes preview only for raster image.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://192.168.0.50:1111/files/"+tok+"/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("index status=%d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "William Mapan") || !strings.Contains(body, "frame 01.png") || !strings.Contains(body, "study;01.svg") {
		t.Fatalf("index missing expected work/files: %s", body)
	}
	if strings.Contains(body, ".tmp-hidden") || strings.Contains(body, "escape.png") {
		t.Fatalf("index leaked hidden file or symlink: %s", body)
	}
	if !strings.Contains(body, `src="preview/frame%2001.png"`) {
		t.Fatalf("expected raster preview img tag in index: %s", body)
	}
	if strings.Contains(body, `src="preview/study`) {
		t.Fatalf("svg must not render as inline preview: %s", body)
	}
	if !strings.Contains(body, "<time datetime=") || !strings.Contains(body, "UTC</time>") {
		t.Fatalf("expected ISO datetime + UTC fallback in index: %s", body)
	}
	if gotCSP := rec.Header().Get("Content-Security-Policy"); !strings.Contains(gotCSP, "script-src 'sha256-") || strings.Contains(gotCSP, "script-src 'unsafe-inline'") {
		t.Fatalf("expected strict SHA-256 script-src CSP, got: %q", gotCSP)
	}

	// Download serves attachment with sandbox CSP and RFC 5987 percent-encoded ';'; SVG is forced to octet-stream.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://192.168.0.50:1111/files/"+tok+"/download/study%3B01.svg", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("svg download status=%d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/octet-stream" {
		t.Fatalf("svg download Content-Type=%q, want application/octet-stream", got)
	}
	disp := rec.Header().Get("Content-Disposition")
	if !strings.Contains(disp, `filename="study_01.svg"`) || !strings.Contains(disp, `filename*=UTF-8''study%3B01.svg`) {
		t.Fatalf("bad Content-Disposition for semicolon filename: %q", disp)
	}
	if rec.Header().Get("Content-Security-Policy") != fileCSP {
		t.Fatalf("missing sandbox CSP: %q", rec.Header().Get("Content-Security-Policy"))
	}

	// Preview allows PNG, refuses SVG and symlinks.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://192.168.0.50:1111/files/"+tok+"/preview/frame%2001.png", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "png-bytes" || rec.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("png preview failed: status=%d ct=%q body=%q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
	for _, bad := range []string{
		"/files/" + tok + "/preview/study%3B01.svg",
		"/files/" + tok + "/download/escape.png",
		"/files/" + tok + "/download/.tmp-hidden",
		"/files/" + tok + "/download/..%2Foutside.txt",
	} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://192.168.0.50:1111"+bad, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s: status=%d, want 404", bad, rec.Code)
		}
	}

	// POST is rejected.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "http://192.168.0.50:1111/files/"+tok+"/", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status=%d, want 405", rec.Code)
	}
}

type fakeOverlaySender struct {
	mu    sync.Mutex
	calls []overlayCall
	ch    chan overlayCall
}

type overlayCall struct {
	owner  string
	state  string
	fields map[string]any
}

func (f *fakeOverlaySender) SetOverlay(_ context.Context, owner, state string, fields map[string]any) error {
	call := overlayCall{owner: owner, state: state, fields: fields}
	f.mu.Lock()
	f.calls = append(f.calls, call)
	f.mu.Unlock()
	f.ch <- call
	return nil
}

func TestCoordinatorShowsHidesAndReplaysQROverlay(t *testing.T) {
	sender := &fakeOverlaySender{ch: make(chan overlayCall, 16)}
	ctrl := overlay.New(overlay.NewRouter(map[string]overlay.Painter{
		"workfiles:": NewPainter(sender, zap.NewNop()),
	}))
	store := NewStore(t.TempDir())
	coord := NewCoordinator(ctrl, store, func() string { return "192.168.0.55" }, 1111, zap.NewNop())

	// Show request mints token and sends QR overlay.
	coord.HandleSnapshot(context.Background(), playerlink.Snapshot{
		WorkFiles: &playerlink.WorkFilesState{
			Occurrence: "occ-1",
			WorkKey:    testWorkKey,
			Title:      "Test Work",
			Visible:    true,
			Seq:        1,
		},
	}, false)
	select {
	case call := <-sender.ch:
		if call.owner != "work_files" || call.state != "qr" {
			t.Fatalf("unexpected show call: %+v", call)
		}
		rawURL, _ := call.fields["url"].(string)
		if !strings.HasPrefix(rawURL, "http://192.168.0.55:1111/files/") || !strings.HasSuffix(rawURL, "/") {
			t.Fatalf("unexpected QR url: %q", rawURL)
		}
		tok := strings.TrimSuffix(strings.TrimPrefix(rawURL, "http://192.168.0.55:1111/files/"), "/")
		if _, ok := store.Lookup(tok); !ok {
			t.Fatalf("minted token %q not found in store", tok)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for QR overlay show")
	}

	// Duplicate non-initial snapshot with same occurrence+seq is a no-op.
	coord.HandleSnapshot(context.Background(), playerlink.Snapshot{
		WorkFiles: &playerlink.WorkFilesState{
			Occurrence: "occ-1",
			WorkKey:    testWorkKey,
			Title:      "Test Work",
			Visible:    true,
			Seq:        1,
		},
	}, false)

	// Initial snapshot after reconnect with no player overlay replays the QR (F6).
	coord.HandleSnapshot(context.Background(), playerlink.Snapshot{
		WorkFiles: &playerlink.WorkFilesState{
			Occurrence: "occ-1",
			WorkKey:    testWorkKey,
			Title:      "Test Work",
			Visible:    true,
			Seq:        1,
		},
		Overlay: nil,
	}, true)
	select {
	case call := <-sender.ch:
		if call.owner != "work_files" || call.state != "qr" {
			t.Fatalf("unexpected replay call: %+v", call)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for QR overlay replay on initial snapshot")
	}

	// Hide request clears overlay.
	coord.HandleSnapshot(context.Background(), playerlink.Snapshot{
		WorkFiles: &playerlink.WorkFilesState{
			Occurrence: "occ-1",
			WorkKey:    testWorkKey,
			Title:      "Test Work",
			Visible:    false,
			Seq:        2,
		},
	}, false)
	select {
	case call := <-sender.ch:
		if call.owner != "work_files" || call.state != "hidden" {
			t.Fatalf("unexpected hide call: %+v", call)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for QR overlay hide")
	}

	// Offline / no LAN IP shows unavailable overlay.
	offlineCoord := NewCoordinator(ctrl, store, func() string { return "" }, 1111, zap.NewNop())
	offlineCoord.HandleSnapshot(context.Background(), playerlink.Snapshot{
		WorkFiles: &playerlink.WorkFilesState{
			Occurrence: "occ-2",
			WorkKey:    testWorkKey,
			Title:      "Offline Work",
			Visible:    true,
			Seq:        1,
		},
	}, false)
	select {
	case call := <-sender.ch:
		if call.owner != "work_files" || call.state != "unavailable" {
			t.Fatalf("unexpected unavailable call: %+v", call)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for unavailable overlay")
	}
}

// TestCoordinatorWorksAfterSetupSweepStaleOverlay pins F2: on a claimed online
// device, setupui.SweepStaleOverlay() must leave overlay.Controller empty so
// workfiles' Automatic overlay is admitted.
func TestCoordinatorWorksAfterSetupSweepStaleOverlay(t *testing.T) {
	sender := &fakeOverlaySender{ch: make(chan overlayCall, 16)}
	setupSvc := setupui.New(sender, zap.NewNop())
	ctrl := overlay.New(overlay.NewRouter(map[string]overlay.Painter{
		"setup:":     setupSvc.Painter(),
		"workfiles:": NewPainter(sender, zap.NewNop()),
	}))
	setupSvc.SetController(ctrl)

	store := NewStore(t.TempDir())
	coord := NewCoordinator(ctrl, store, func() string { return "192.168.0.55" }, 1111, zap.NewNop())

	// Claimed device boot sweep.
	setupSvc.SweepStaleOverlay()
	select {
	case call := <-sender.ch:
		if call.owner != "setup" || call.state != "hidden" {
			t.Fatalf("unexpected sweep call: %+v", call)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for setup sweep")
	}

	// Work calls window.ff1.showFiles() on that claimed device.
	coord.HandleSnapshot(context.Background(), playerlink.Snapshot{
		WorkFiles: &playerlink.WorkFilesState{
			Occurrence: "occ-claimed",
			WorkKey:    testWorkKey,
			Title:      "Claimed Work",
			Visible:    true,
			Seq:        1,
		},
	}, false)
	select {
	case call := <-sender.ch:
		if call.owner != "work_files" || call.state != "qr" {
			t.Fatalf("expected work_files QR after setup sweep, got: %+v", call)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("work_files QR was blocked after setupui.SweepStaleOverlay()")
	}
}
