package ipfs

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/feral-file/ffos-user/components/feral-controld/contentpath"
)

// lonely is a node no peer answers: it has nothing until blocks are imported.
type lonely struct {
	node
	imported atomic.Pointer[string]
	refuse   bool
}

func (l *lonely) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, "/dag/import") {
		f, _, err := r.FormFile("file")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		b, _ := io.ReadAll(f)
		if l.refuse {
			http.Error(w, `{"Message":"mismatch in content integrity"}`, http.StatusInternalServerError)
			return
		}
		if s := string(b); s != "partial" { // accepted, but not the whole work
			l.imported.Store(&s)
		}
		return
	}
	if l.imported.Load() == nil {
		<-r.Context().Done()
		return
	}
	l.node.ServeHTTP(w, r)
}

type web func(r *http.Request) (int, string, string)

func (f web) Do(r *http.Request) (*http.Response, error) {
	code, contentType, body := f(r)
	if code == 0 {
		return nil, errors.New("connection refused")
	}
	return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": {contentType}}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestGatewaysAreAskedWhenNoPeerDelivers(t *testing.T) {
	const car = "application/vnd.ipld.car; version=1"
	limits := Limits{MaxFileBytes: 64, MaxTreeBytes: 64, MaxPaths: 9, MaxDepth: 9, Stall: 300 * time.Millisecond, PeerWait: 50 * time.Millisecond}
	ref, ok := contentpath.ParseIPFS("ipfs://" + root + "/art/clip.mp4")
	require.True(t, ok)
	for name, tc := range map[string]struct {
		peers  bool // the node has the work already
		refuse bool
		answer map[string][3]any // by host
		asked  []string
		err    error
	}{
		"peers have it": {peers: true},
		"the playlist's own gateway first": {
			answer: map[string][3]any{"own.example": {200, car, "blocks"}}, asked: []string{"own.example"}},
		"one that is down or serves pages is passed over": {
			answer: map[string][3]any{"own.example": {403, "text/html", "blocked"}, "one.example": {200, "text/html", "<html>"}, "two.example": {200, car, "blocks"}},
			asked:  []string{"own.example", "one.example", "two.example"}},
		"an archive that lacks blocks does not end the search": {
			answer: map[string][3]any{"own.example": {200, car, "partial"}, "one.example": {200, car, "blocks"}},
			asked:  []string{"own.example", "own.example", "one.example"}},
		"blocks the node refuses bring nothing": {
			refuse: true, answer: map[string][3]any{"own.example": {200, car, "bad"}},
			asked: []string{"own.example", "one.example", "two.example"}, err: ErrStalled},
		"an endless archive is cut off": {
			answer: map[string][3]any{"own.example": {200, car, strings.Repeat("x", 1000)}},
			asked:  []string{"own.example", "one.example", "two.example"}, err: ErrStalled},
	} {
		t.Run(name, func(t *testing.T) {
			n := &lonely{node: node{files: page}, refuse: tc.refuse}
			if tc.peers {
				n.imported.Store(new(string))
			}
			r := testReader(t, n, limits)
			var asked []string
			r.UseGateways(web(func(q *http.Request) (int, string, string) {
				asked = append(asked, q.URL.Host)
				want := "/ipfs/" + root + "/art/clip.mp4"
				if q.URL.Query().Get("dag-scope") == "all" {
					want = "/ipfs/" + root
				}
				assert.Equal(t, want, q.URL.Path)
				a, ok := tc.answer[q.URL.Host]
				if !ok {
					return 0, "", ""
				}
				return a[0].(int), a[1].(string), a[2].(string)
			}), []string{"https://one.example", "https://two.example"})
			tree, err := r.Fetch(t.Context(), ref, "https://own.example", t.TempDir())
			assert.Equal(t, tc.asked, asked)
			if tc.err != nil {
				require.ErrorIs(t, err, tc.err)
				return
			}
			require.NoError(t, err)
			assert.Contains(t, tree.Files, "art/clip.mp4")
		})
	}
}

// A full disk is the caller's to solve, not a reason to ask the next gateway.
func TestGatewayImportReportsAFullDisk(t *testing.T) {
	n := &lonely{node: node{files: page}}
	r := testReader(t, n, Limits{MaxFileBytes: 1 << 30, MaxTreeBytes: 1 << 30, MinFreeBytes: 100, Stall: time.Second, PeerWait: 50 * time.Millisecond})
	r.free = func(string) (int64, error) { return 10, nil }
	asked := 0
	r.UseGateways(web(func(*http.Request) (int, string, string) {
		asked++
		return 200, "application/vnd.ipld.car", strings.Repeat("x", spaceCheckBytes+1<<20)
	}), []string{"https://one.example", "https://two.example"})
	ref, _ := contentpath.ParseIPFS("ipfs://" + root + "/art/clip.mp4")
	_, err := r.Fetch(t.Context(), ref, "", t.TempDir())
	var full *DiskFullError
	require.ErrorAs(t, err, &full)
	assert.Positive(t, full.Need)
	assert.Equal(t, 1, asked)
}
