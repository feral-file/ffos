package offlinecache

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/display-protocol/dp1-go/extension/playlists"
	dp1playlist "github.com/display-protocol/dp1-go/playlist"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/feral-file/ffos-user/components/feral-controld/contentpath"
	"github.com/feral-file/ffos-user/components/feral-controld/dp1"
	"github.com/feral-file/ffos-user/components/feral-controld/ipfs"
	"github.com/feral-file/ffos-user/components/feral-controld/wrapper"
)

// This file holds the ONE capture-guard test that uses a real browser
// (the shipped feral-display) instead of a scripted CDPSession. Every other guard test in this
// package drives a fake session, which pins what the capturer does with
// the events it is handed but can say nothing about whether Chromium
// actually hands it those events — whether Fetch interception is armed
// before the page can issue its first request, and whether it reaches
// requests made from a worker rather than the root document. Those are
// assumptions about another program's behavior, and the fake cannot
// falsify them; only a browser can.
//
// What this test does NOT establish, stated plainly so nobody reads more
// into a pass than is there: it does not cover a true cross-site OOPIF,
// which needs two real registrable domains and therefore real DNS, so
// that leg remains covered only by the fake-session tests. It also does
// not exercise the systemd scope, which is orthogonal to the guard.
//
// WHERE THIS ACTUALLY RUNS, because the answer is not "everywhere" and
// assuming otherwise makes the coverage look broader than it is: it needs
// a feral-display that both exists AND launches. CI and desktops have no
// feral-display, so there this SKIPS. Today the only place it really
// executes is the FF1. Do not read a green CI run as evidence this passed.
//
// Adding --no-sandbox to make CI run it would mean testing a spawn we do
// not ship, which is worse than skipping.
//
// Run through the synthetic routing fixture. Once configured, failed startup fails the test.

func findCaptureBrowserForTest() string {
	if p := os.Getenv("FFOS_CAPTURE_BROWSER_BIN"); p != "" {
		return p
	}
	if p, err := exec.LookPath(HeadlessBinaryPath); err == nil {
		return p
	}
	return ""
}

// freeTCPPortForTest reserves a port by binding and immediately closing.
// Racy in principle; acceptable here because the alternative (letting
// Chromium pick via --remote-debugging-port=0 and parsing DevToolsPort)
// is not reachable through the Downloader seam this test exists to
// exercise as-shipped.
func freeTCPPortForTest(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := l.Addr().(*net.TCPAddr).Port
	require.NoError(t, l.Close())
	return port
}

// TestCapturer_RealBrowser_LoopbackRequestsNeverLeaveTheBrowser is the
// end-to-end statement of the guard's purpose: a captured artwork cannot
// reach a loopback service, no matter which browsing context it asks
// from.
//
// The isolated routing fixture serves a real origin for the blob worker.
// Two assertions, and the second is what keeps the first honest:
//
//  1. the victim listener recorded zero connections, and
//  2. the capturer logged a matching denial for each victim request.
//
// (1) alone would pass just as happily if Chromium never started, the
// page never loaded, or the script never ran — the exact failures most
// likely to make a browser test quietly vacuous. (2) proves the requests
// were really issued and really stopped.
func TestCapturer_RealBrowser_LoopbackRequestsNeverLeaveTheBrowser(t *testing.T) {
	binary := findCaptureBrowserForTest()
	if binary == "" {
		t.Skip("no feral-display binary found; set FFOS_CAPTURE_BROWSER_BIN to run this test")
	}

	// The victim: a loopback listener standing in for any local service
	// (controld's own API, the DevTools endpoint, a metrics port). Counts
	// at the ACCEPT layer, not the HTTP handler, so even a connection
	// whose request never completes is still recorded as a breach.
	var hits int64
	victim, lerr := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, lerr)
	defer func() { _ = victim.Close() }()
	victimAddr := victim.Addr().String()
	go func() {
		for {
			conn, aerr := victim.Accept()
			if aerr != nil {
				return
			}
			atomic.AddInt64(&hits, 1)
			_ = conn.Close()
		}
	}()
	victimURL := "http://" + victimAddr + "/breach"

	// Serve the page in the peer namespace without a test-only LAN grant.
	fixture := os.Getenv("FFOS_CAPTURE_FIXTURE")
	if fixture != "isolated-peer" {
		t.Skip("run via egress_public_route_test.sh with the offlinecache test binary")
	}
	// Four contexts, because the guard has to hold in all of them: the
	// root document (fetch and a subresource load), an iframe, and a
	// dedicated worker. The worker is contained by a DIFFERENT mechanism
	// than the other three — see the worker assertion at the bottom.
	html := strings.NewReplacer("__URL__", victimURL).Replace(
		`<html><body><script>
new WebSocket("__URL__/websocket".replace("http:", "ws:"));
fetch('__URL__/root-fetch').catch(function(){});
var i = new Image(); i.src = '__URL__/root-img';
var f = document.createElement('iframe');
f.src = '/iframe.html';
document.body.appendChild(f);
var b = new Blob(["fetch('__URL__/worker-fetch').catch(function(){});"], {type:'text/javascript'});
new Worker(URL.createObjectURL(b));
</script></body></html>`)
	iframeHTML := strings.NewReplacer("__URL__", victimURL).Replace(
		`<html><body><script>fetch('__URL__/iframe-fetch').catch(function(){});</script></body></html>`)

	require.NoError(t, os.WriteFile("index.html", []byte(html), 0600))
	require.NoError(t, os.WriteFile("iframe.html", []byte(iframeHTML), 0600))
	page := "http://93.184.216.34:18080/index.html"
	core, logs := observer.New(zap.WarnLevel)
	logger := zap.New(core)

	// Deliberately NOT t.TempDir: its cleanup is a hard test failure, and
	// Chromium's profile directory keeps being written for a moment after
	// Close() returns, so t.TempDir turns an orderly shutdown race into a
	// red test that says nothing about the guard. Observed on the FF1.
	tmp, err := os.MkdirTemp("", "capture-guard-browser-")
	require.NoError(t, err)
	defer func() { _ = os.RemoveAll(tmp) }()
	downloader := NewDownloader(
		binary,
		filepath.Join(tmp, "chrome-profile"),
		freeTCPPortForTest(t),
		30*time.Second,
		HeadlessLimits{}, // scope/pin disabled: orthogonal to the guard
		wrapper.NewExec(),
		wrapper.NewOS(),
		wrapper.NewClock(),
		wrapper.NewHTTPClient(),
		logger,
	)

	cap := NewCapturer(
		downloader,
		wrapper.NewWebSocketDialer(websocket.DefaultDialer),
		wrapper.NewHTTPClient(),                      // CDP discovery: loopback by design, must stay unguarded
		newGuardedHTTPClient(net.DefaultResolver, 0), // resource bodies: guarded
		net.DefaultResolver,
		NewStore(filepath.Join(tmp, "cache"), wrapper.NewOS(), wrapper.NewJSON(), logger),
		wrapper.NewJSON(),
		wrapper.NewIO(),
		wrapper.NewClock(),
		1<<20,
		logger,
	)
	defer func() { _ = cap.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	// A capture error is not a failure condition here. This page has no
	// capturable resources by construction, and the question under test
	// is what escaped the browser, not what got stored.
	//
	_, cerr := cap.Capture(ctx, dp1playlist.PlaylistItem{ID: "browser-guard", Source: page}, 8000)
	if errors.Is(cerr, ErrHeadlessNotReady) {
		t.Fatalf("isolated browser did not start: %v", cerr)
	}
	if cerr != nil {
		t.Logf("capture returned %v (not a failure for this test)", cerr)
	}

	require.Equal(t, int64(0), atomic.LoadInt64(&hits),
		"the capture browser reached the loopback victim %s: the guard did not hold", victimAddr)

	var blocked []string
	for _, e := range logs.All() {
		if !strings.Contains(e.Message, "blocked page request") {
			continue
		}
		blocked = append(blocked, e.Message+" "+fmt.Sprint(e.ContextMap()))
	}
	t.Logf("guard blocked %d request(s):\n%s", len(blocked), strings.Join(blocked, "\n"))
	require.NotEmpty(t, blocked,
		"no blocked-request log: the page never reached the guard, so the zero-hit result above proves nothing")

	all := strings.Join(blocked, "\n")
	for _, leg := range []string{"root-fetch", "root-img", "iframe-fetch"} {
		require.Contains(t, all, fmt.Sprint(deniedRequestID(victimURL+"/"+leg)),
			"the %s request never reached the guard; this leg of the test is vacuous", leg)
	}
	require.NotContains(t, all, victimAddr, "denials must not log the URL")

	// The worker leg, and the reason it gets its own assertion: Chromium
	// does not implement the Fetch domain on worker targets. Measured on
	// the FF1 — Fetch.enable on a type:worker session returns
	// "cdp error -32601: 'Fetch.enable' wasn't found". So a worker is NOT
	// contained by interception the way the three legs above are; it is
	// contained by staying paused, because armCaptureChildTarget fails
	// closed and never sends Runtime.runIfWaitingForDebugger when it
	// cannot arm interception first.
	//
	// Either outcome is safe, and which one applies is Chromium's choice,
	// not ours — so this accepts both and fails only if the worker
	// ESCAPED both. That is the regression worth pinning: it catches a
	// future edit that "fixes" the -32601 path by resuming the target
	// anyway, which would silently hand every artwork worker an
	// unguarded network.
	var childPaused bool
	for _, e := range logs.All() {
		if strings.Contains(e.Message, "leaving it paused") && fmt.Sprint(e.ContextMap()["type"]) == "worker" {
			childPaused = true
		}
	}
	require.True(t, childPaused || strings.Contains(all, fmt.Sprint(deniedRequestID(victimURL+"/worker-fetch"))),
		"the worker was neither intercepted nor left paused, yet issued no request: "+
			"containment cannot be confirmed, so this leg proves nothing")

	renderer := NewMediaHealthRenderer(cap, MediaHealthRouting{})
	frame, err := renderer.Render(ctx, strings.Replace(page, "index.html", "iframe.html", 1), time.Second)
	require.NoError(t, err)
	require.NotNil(t, frame)
	require.Zero(t, atomic.LoadInt64(&hits), "health render reached the host")
}

// Run only inside the no-uplink namespace created by egress_public_route_test.sh.
// The peer counts TCP accepts independently, including incomplete requests.
func TestPublicArtworkFixture(t *testing.T) {
	if os.Getenv("FFOS_CAPTURE_FIXTURE") != "isolated-peer" {
		t.Skip("requires isolated routing fixture")
	}
	g := sourceGuard{resolver: net.DefaultResolver}
	client := NewGuardedHTTPClient(net.DefaultResolver, 5*time.Second)
	reader := dp1.New(client, wrapper.NewJSON(), wrapper.NewIO(), zap.NewNop(), true, false)
	const origin = "http://93.184.216.34:18080/"
	for _, title := range []string{"initial", "refreshed"} {
		body := fmt.Sprintf(`{"dpVersion":"1.1.0","title":"%s","items":[{"source":"https://example.com/a.html"}]}`, title)
		require.NoError(t, os.WriteFile("playlist.json", []byte(body), 0600))
		playlist, _, err := reader.FetchPlaylist(t.Context(), origin+"playlist.json")
		require.NoError(t, err)
		require.Equal(t, title, playlist.Title)
	}
	_, _, err := reader.FetchPlaylist(t.Context(), origin+"redirect")
	require.ErrorIs(t, err, ErrUnsafeSource)
	dynamic := dp1.Playlist{Playlist: dp1playlist.Playlist{DynamicQuery: &playlists.DynamicQuery{
		Profile: dp1playlist.ProfileGraphQLV1, Endpoint: "http://192.168.250.2:18080/api",
		Query:           "query { items(limit: {{limit}}, offset: {{offset}}) { id } }",
		ResponseMapping: playlists.ResponseMapping{ItemsPath: "data.items", ItemSchema: "dp1/1.0"},
	}}}
	_, err = reader.ProcessDynamicPlaylist(t.Context(), dynamic, false)
	require.ErrorIs(t, err, ErrUnsafeSource)
	for name, client := range map[string]wrapper.HTTPClient{
		"playlist and media": client,
		"health probe":       newGuardedProbeHTTPClientFor(g, 5*time.Second),
	} {
		t.Run(name, func(t *testing.T) {
			resp, err := client.Get("http://93.184.216.34:18080/canary")
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			require.Equal(t, 200, resp.StatusCode)
			for _, path := range []string{"192.168.250.2:18080/canary", "198.18.0.1:18080/canary", "8.8.8.2:18080/canary", "8.8.8.1:18080/canary", "93.184.216.34:18080/redirect"} {
				resp, err = client.Get("http://" + path)
				if resp != nil {
					_ = resp.Body.Close()
				}
				require.ErrorIs(t, err, ErrUnsafeSource, path)
			}
		})
	}
}

// The live fixture provides a fresh HOME, a synthetic media origin and a
// second player process which consumes this exact store with networking off.
func TestDownloadForOfflinePlayback(t *testing.T) {
	if os.Getenv("FFOS_CAPTURE_FIXTURE") != "isolated-peer" {
		t.Skip("requires the isolated playback fixture")
	}
	root := filepath.Join(os.Getenv("HOME"), ".cache", "offline-artworks")
	logger := zap.NewNop()
	store := NewStore(root, wrapper.NewOS(), wrapper.NewJSON(), logger)
	cap := NewMediaCapturer(NewGuardedHTTPClient(net.DefaultResolver, 5*time.Second),
		store, wrapper.NewJSON(), wrapper.NewClock(), 16<<20, logger)
	for _, url := range []string{"http://192.168.250.2:18080/download.mp4", "http://93.184.216.34:18080/redirect"} {
		_, err := cap.Capture(t.Context(), dp1playlist.PlaylistItem{Source: url})
		require.ErrorIs(t, err, ErrUnsafeSource)
	}
	rec, err := cap.Capture(t.Context(), dp1playlist.PlaylistItem{Source: "http://93.184.216.34:18080/download.mp4"})
	require.NoError(t, err)
	require.True(t, rec.Coverage.Complete)
	require.Len(t, rec.Resources, 1)
}

// The isolated node starts empty. Only the fixture gateway has the CAR.
func TestIsolatedIPFSGateway(t *testing.T) {
	cid := os.Getenv("FFOS_FIXTURE_CID")
	if cid == "" || os.Getenv("FFOS_CAPTURE_FIXTURE") != "isolated-peer" {
		t.Skip("requires the isolated Kubo fixture")
	}
	ref, ok := contentpath.ParseIPFS("ipfs://" + cid)
	require.True(t, ok)
	limits := ipfs.DefaultLimits
	limits.PeerWait = 2 * time.Second
	limits.Stall = 5 * time.Second
	reader := ipfs.NewReader("/run/fixture-ipfs.sock", limits)
	reader.UseGateways(NewGuardedHTTPClient(net.DefaultResolver, 5*time.Second), []string{"https://93.184.216.34:18443"})
	tree, err := reader.Fetch(t.Context(), ref, "https://192.168.250.2:18443", t.TempDir())
	require.NoError(t, err)
	defer tree.Release()
	require.Contains(t, tree.Files, "")
	body, err := os.ReadFile(tree.Files[""].Disk)
	require.NoError(t, err)
	require.Equal(t, "artwork-response\n", string(body))
}
