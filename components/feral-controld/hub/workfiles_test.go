package hub

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/workfiles"
	"github.com/feral-file/ffos-user/components/feral-controld/wrapper"
)

func TestHubWorkFilesRoutesEndToEnd(t *testing.T) {
	root := t.TempDir()
	workKey := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	workDir := filepath.Join(root, workKey)
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "output-01.png"), []byte("pngdata"), 0o600); err != nil {
		t.Fatal(err)
	}

	store := workfiles.NewStore(root)
	token, err := store.Mint(workKey, "Mapan Output")
	if err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	server := wrapper.NewHTTPServer(&http.Server{Handler: mux, ReadHeaderTimeout: READ_HEADER_TIMEOUT})
	h := New(context.Background(), nil, nil, nil, nil, server, wrapper.NewJSON(), zap.NewNop())
	h.(interface{ SetWorkFiles(http.Handler) }).SetWorkFiles(workfiles.NewHandler(store, zap.NewNop()))

	// Direct LAN browser navigation (phone scanning QR) succeeds.
	req := httptest.NewRequest(http.MethodGet, "http://192.168.0.50:1111/files/"+token+"/", nil)
	req.RemoteAddr = "192.168.0.88:52000"
	req.Header.Set("Sec-Fetch-Site", "none")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "output-01.png") {
		t.Fatalf("LAN browser index failed: status=%d body=%q", rec.Code, rec.Body.String())
	}

	// Same-origin download succeeds.
	dlReq := httptest.NewRequest(http.MethodGet, "http://192.168.0.50:1111/files/"+token+"/download/output-01.png", nil)
	dlReq.RemoteAddr = "192.168.0.88:52001"
	dlReq.Header.Set("Sec-Fetch-Site", "same-origin")
	dlRec := httptest.NewRecorder()
	mux.ServeHTTP(dlRec, dlReq)
	if dlRec.Code != http.StatusOK || dlRec.Body.String() != "pngdata" {
		t.Fatalf("LAN download failed: status=%d body=%q", dlRec.Code, dlRec.Body.String())
	}

	// Cross-site browser request is blocked by middleware.
	xsReq := httptest.NewRequest(http.MethodGet, "http://192.168.0.50:1111/files/"+token+"/", nil)
	xsReq.RemoteAddr = "192.168.0.88:52002"
	xsReq.Header.Set("Sec-Fetch-Site", "cross-site")
	xsRec := httptest.NewRecorder()
	mux.ServeHTTP(xsRec, xsReq)
	if xsRec.Code != http.StatusForbidden {
		t.Fatalf("cross-site status=%d, want 403", xsRec.Code)
	}

	// Non-local source IP is blocked by middleware.
	wanReq := httptest.NewRequest(http.MethodGet, "http://192.168.0.50:1111/files/"+token+"/", nil)
	wanReq.RemoteAddr = "8.8.8.8:52003"
	wanRec := httptest.NewRecorder()
	mux.ServeHTTP(wanRec, wanReq)
	if wanRec.Code != http.StatusForbidden {
		t.Fatalf("non-local source status=%d, want 403", wanRec.Code)
	}

	// DNS rebinding host is blocked by middleware.
	rebindReq := httptest.NewRequest(http.MethodGet, "http://attacker.example:1111/files/"+token+"/", nil)
	rebindReq.RemoteAddr = "192.168.0.88:52004"
	rebindRec := httptest.NewRecorder()
	mux.ServeHTTP(rebindRec, rebindReq)
	if rebindRec.Code != http.StatusForbidden {
		t.Fatalf("rebinding host status=%d, want 403", rebindRec.Code)
	}
}
