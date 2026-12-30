package tezosstorage

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

const mandalaAddr = "KT1DKBvxiwDR7qazNuuxCxY2AaXnoytmDE7H"

// fakeNode is one Tezos node's RPC: a head, one contract's script, and the
// values of the contract's %metadata big map (id 1224 in the recorded
// script), served only for levels the node has reached.
type fakeNode struct {
	chainID  string
	level    int64
	script   []byte
	metadata map[string][]byte // key -> value; absent keys answer 404
	bigMapID string

	mu       sync.Mutex
	requests []string
	// status overrides every answer when non-zero (an unreachable node).
	status int
	// huge makes the big-map answer this many bytes of hex, to test caps.
	hugeHex int
}

func newFakeNode(t *testing.T, level int64) (*fakeNode, string) {
	t.Helper()
	script, err := os.ReadFile("testdata/mandala_script.json")
	require.NoError(t, err)
	// The fixture keeps only the storage type, as the real script does; the
	// resolver finds it by prim name.
	n := &fakeNode{chainID: MainnetChainID, level: level, script: script, metadata: map[string][]byte{}, bigMapID: "1224"}
	srv := httptest.NewServer(n)
	t.Cleanup(srv.Close)
	return n, srv.URL
}

func (n *fakeNode) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	n.mu.Lock()
	n.requests = append(n.requests, r.URL.Path)
	status, level, huge := n.status, n.level, n.hugeHex
	n.mu.Unlock()
	if status != 0 {
		w.WriteHeader(status)
		return
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	// chains/main/blocks/<b>/...
	if len(parts) < 5 || parts[0] != "chains" || parts[2] != "blocks" {
		w.WriteHeader(404)
		return
	}
	block, rest := parts[3], parts[4:]
	if len(rest) == 1 && rest[0] == "header" && block == "head" {
		_, _ = fmt.Fprintf(w, `{"chain_id":%q,"level":%d}`, n.chainID, level)
		return
	}
	lv, err := strconv.ParseInt(block, 10, 64)
	if err != nil || lv > level {
		w.WriteHeader(404)
		return
	}
	switch {
	case len(rest) == 4 && rest[0] == "context" && rest[1] == "contracts" && rest[3] == "script":
		if rest[2] != mandalaAddr {
			w.WriteHeader(404)
			return
		}
		_, _ = w.Write(n.script)
	case len(rest) == 4 && rest[0] == "context" && rest[1] == "big_maps":
		if rest[2] != n.bigMapID {
			w.WriteHeader(404)
			return
		}
		if huge > 0 {
			_, _ = fmt.Fprintf(w, `{"bytes":"%s"}`, strings.Repeat("ab", huge))
			return
		}
		for k, v := range n.metadata {
			if ScriptExpr(k) == rest[3] {
				_, _ = fmt.Fprintf(w, `{"bytes":"%x"}`, v)
				return
			}
		}
		w.WriteHeader(404)
	default:
		w.WriteHeader(404)
	}
}

func (n *fakeNode) count(sub string) int {
	n.mu.Lock()
	defer n.mu.Unlock()
	c := 0
	for _, r := range n.requests {
		if strings.Contains(r, sub) {
			c++
		}
	}
	return c
}

func resolverOver(urls ...string) *Resolver {
	r := NewResolver(Endpoints{Mainnet: urls}, nil, zap.NewNop())
	n := r.networks[Mainnet]
	n.headBudget, n.confirmBudget = 2*time.Second, 2*time.Second
	return r
}

var req001 = Request{Contract: mandalaAddr, Network: Mainnet, Key: "001"}

func TestResolveReadsAValueAtAPinnedBlock(t *testing.T) {
	a, au := newFakeNode(t, 1000)
	b, bu := newFakeNode(t, 1001)
	c, cu := newFakeNode(t, 1002)
	for _, n := range []*fakeNode{a, b, c} {
		n.metadata["001"] = []byte("<svg/>")
	}
	w, err := resolverOver(au, bu, cu).Resolve(context.Background(), req001)
	require.NoError(t, err)
	assert.Equal(t, []byte("<svg/>"), w.Body)
	assert.Equal(t, "text/html", w.ContentType)
	assert.Equal(t, int64(1001-pinDepth), w.Block, "the lower median head minus pinDepth")
	assert.True(t, w.Confirmed)
	assert.Equal(t, bu, w.ConfirmedBy)
	assert.Equal(t, au, w.ReadFrom)
	// Every content call used the pinned level, never "head".
	for _, n := range []*fakeNode{a, b} {
		assert.Zero(t, n.count("/head/context"))
	}
	assert.Equal(t, 1, a.count("/script"), "the script is read once per node per read")
	assert.Zero(t, c.count("/script"), "a third node is not asked")
}

func TestResolveTwoNodesDisagree(t *testing.T) {
	a, au := newFakeNode(t, 1000)
	b, bu := newFakeNode(t, 1000)
	a.metadata["001"] = []byte("honest")
	b.metadata["001"] = []byte("lies")
	_, err := resolverOver(au, bu).Resolve(context.Background(), req001)
	require.ErrorIs(t, err, ErrDisagree)
}

func TestResolveSecondNodeSaysTheKeyIsAbsent(t *testing.T) {
	a, au := newFakeNode(t, 1000)
	_, bu := newFakeNode(t, 1000)
	a.metadata["001"] = []byte("fabricated")
	_, err := resolverOver(au, bu).Resolve(context.Background(), req001)
	require.ErrorIs(t, err, ErrDisagree)
}

func TestResolveSecondNodeUnreachableStillServes(t *testing.T) {
	a, au := newFakeNode(t, 1000)
	a.metadata["001"] = []byte("v")
	down, downU := newFakeNode(t, 1000)
	down.status = 503
	w, err := resolverOver(au, downU).Resolve(context.Background(), req001)
	require.NoError(t, err)
	assert.Equal(t, []byte("v"), w.Body)
	assert.False(t, w.Confirmed)
}

// A node that reports a head but lacks the pinned block answers 404 for it,
// which is "no opinion", never a disagreement.
func TestResolveSecondNodeBehindThePinnedBlockIsNoOpinion(t *testing.T) {
	a, au := newFakeNode(t, 1000)
	a.metadata["001"] = []byte("v")
	b, bu := newFakeNode(t, 1000)
	b.metadata["001"] = []byte("other")
	// b reports head 1000 on the survey but then serves nothing at the pin,
	// as a lagging member of a load-balanced pool does.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/header") {
			b.ServeHTTP(w, r)
			return
		}
		w.WriteHeader(404)
	}))
	t.Cleanup(srv.Close)
	_ = bu
	w, err := resolverOver(au, srv.URL).Resolve(context.Background(), req001)
	require.NoError(t, err)
	assert.False(t, w.Confirmed)
}

func TestResolveSkipsANodeOnAnotherChain(t *testing.T) {
	a, au := newFakeNode(t, 1000)
	a.chainID = "NetXnHfVqm9iesp" // ghostnet-style id
	a.metadata["001"] = []byte("wrong chain")
	b, bu := newFakeNode(t, 1000)
	b.metadata["001"] = []byte("right")
	w, err := resolverOver(au, bu).Resolve(context.Background(), req001)
	require.NoError(t, err)
	assert.Equal(t, []byte("right"), w.Body)
	assert.Equal(t, bu, w.ReadFrom)
	assert.Zero(t, a.count("/script"), "a node on the wrong chain is never read from")
}

// A node that reports a head far above the rest cannot move the pin to a
// block honest nodes lack.
func TestResolveALyingHeadDoesNotSetThePin(t *testing.T) {
	a, au := newFakeNode(t, 5_000_000)
	b, bu := newFakeNode(t, 1000)
	c, cu := newFakeNode(t, 1001)
	for _, n := range []*fakeNode{a, b, c} {
		n.metadata["001"] = []byte("v")
	}
	// a answers any level, so it cannot be told apart by what it serves; its
	// head must still not be the pin.
	a.level = 5_000_000
	w, err := resolverOver(au, bu, cu).Resolve(context.Background(), req001)
	require.NoError(t, err)
	assert.Equal(t, int64(1001-pinDepth), w.Block)
}

func TestResolveTwoWildlyDifferentHeadsAreRefused(t *testing.T) {
	_, au := newFakeNode(t, 1000)
	_, bu := newFakeNode(t, 1000+maxHeadSpread+1)
	_, err := resolverOver(au, bu).Resolve(context.Background(), req001)
	require.ErrorIs(t, err, ErrDisagree)
}

// An answer about the work is one node's word like any other: the next
// reachable node is asked before "absent" stands.
func TestResolveAbsentKeyIsConfirmedByASecondNode(t *testing.T) {
	a, au := newFakeNode(t, 1000)
	b, bu := newFakeNode(t, 1000)
	_, err := resolverOver(au, bu).Resolve(context.Background(), Request{Contract: mandalaAddr, Network: Mainnet, Key: "nope"})
	require.ErrorIs(t, err, ErrNotFound)
	assert.Equal(t, 1, a.count("/big_maps/"))
	assert.Equal(t, 1, b.count("/big_maps/"), "the second node is asked about the key too")
}

func TestResolveALyingAbsenceDoesNotHideAWork(t *testing.T) {
	// A node that answers 404 for the value while serving the script, and one
	// that holds it, in either order: never "not found", always a visible
	// disagreement.
	for _, liarFirst := range []bool{true, false} {
		liar, lu := newFakeNode(t, 1000)
		honest, hu := newFakeNode(t, 1000)
		honest.metadata["001"] = []byte("real")
		urls := []string{hu, lu}
		if liarFirst {
			urls = []string{lu, hu}
		}
		_, err := resolverOver(urls...).Resolve(context.Background(), req001)
		require.ErrorIs(t, err, ErrDisagree, "liarFirst=%v", liarFirst)
		assert.NotErrorIs(t, err, ErrNotFound)
		_ = liar
	}
}

func TestResolveAbsentKeyWithNoSecondOpinionStands(t *testing.T) {
	_, au := newFakeNode(t, 1000)
	down, du := newFakeNode(t, 1000)
	down.status = 503
	_, err := resolverOver(au, du).Resolve(context.Background(), Request{Contract: mandalaAddr, Network: Mainnet, Key: "nope"})
	require.ErrorIs(t, err, ErrNotFound)
}

func TestResolveTooLargeOnBothAndMixedNegatives(t *testing.T) {
	a, au := newFakeNode(t, 1000)
	b, bu := newFakeNode(t, 1000)
	a.hugeHex, b.hugeHex = 2*MaxWorkBytes, 2*MaxWorkBytes
	_, err := resolverOver(au, bu).Resolve(context.Background(), req001)
	require.ErrorIs(t, err, ErrTooLarge)
	// One says too large, the other says absent: not the same answer.
	b.hugeHex = 0
	_, err = resolverOver(au, bu).Resolve(context.Background(), req001)
	require.ErrorIs(t, err, ErrDisagree)
}

func TestResolveNetworkOtherThanMainnet(t *testing.T) {
	_, au := newFakeNode(t, 1000)
	_, err := resolverOver(au).Resolve(context.Background(), Request{Contract: mandalaAddr, Network: "ghostnet", Key: "x"})
	require.ErrorIs(t, err, ErrUnsupported)
	assert.Contains(t, err.Error(), "ghostnet")
}

func TestResolveOversizedValueIsRefusedBeforeItIsAllocated(t *testing.T) {
	a, au := newFakeNode(t, 1000)
	a.hugeHex = 2 * MaxWorkBytes // far past the cap: the body is cut at the cap, never read whole
	_, err := resolverOver(au).Resolve(context.Background(), req001)
	require.ErrorIs(t, err, ErrTooLarge)

	// Exactly at the cap is served; one byte over is not.
	a.hugeHex = MaxWorkBytes
	w, err := resolverOver(au).Resolve(context.Background(), req001)
	require.NoError(t, err)
	assert.Len(t, w.Body, MaxWorkBytes)
	a.hugeHex = MaxWorkBytes + 1
	_, err = resolverOver(au).Resolve(context.Background(), req001)
	require.ErrorIs(t, err, ErrTooLarge)
}

func TestResolveOversizedScriptIsAFailureOfTheNode(t *testing.T) {
	a, au := newFakeNode(t, 1000)
	a.script = []byte(strings.Repeat(" ", maxScriptBytes+10))
	_, err := resolverOver(au).Resolve(context.Background(), req001)
	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrNotFound)
}

func TestResolveFailsOverFromABrokenFirstNode(t *testing.T) {
	a, au := newFakeNode(t, 1000)
	a.script = []byte(`not json`)
	b, bu := newFakeNode(t, 1000)
	b.metadata["001"] = []byte("v")
	w, err := resolverOver(au, bu).Resolve(context.Background(), req001)
	require.NoError(t, err)
	assert.Equal(t, bu, w.ReadFrom)
}

func TestMergeEndpoints(t *testing.T) {
	got := MergeEndpoints(map[string][]string{
		Mainnet:    {"https://node.example/", "http://insecure.example", "https://u:p@creds.example", "https://q.example/?x=1"},
		"ghostnet": {"https://ghost.example"},
	}, zap.NewNop())
	assert.Equal(t, []string{"https://node.example"}, got[Mainnet])
	assert.NotContains(t, got, "ghostnet")
	assert.Equal(t, DefaultEndpoints[Mainnet], MergeEndpoints(map[string][]string{Mainnet: {"http://x"}}, zap.NewNop())[Mainnet], "nothing usable keeps the defaults")
	assert.Equal(t, DefaultEndpoints, MergeEndpoints(nil, zap.NewNop()))
}

// The live read: skipped unless asked for, because no test dials a public
// node. TEZOSSTORAGE_LIVE=1 go test ./tezosstorage -run Live -v
func TestLiveMainnetRead(t *testing.T) {
	if os.Getenv("TEZOSSTORAGE_LIVE") == "" {
		t.Skip("set TEZOSSTORAGE_LIVE=1 to read from the public mainnet nodes")
	}
	r := NewResolver(MergeEndpoints(nil, zap.NewNop()), nil, zap.NewExample())
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	w, err := r.Resolve(ctx, req001)
	require.NoError(t, err)
	t.Logf("001: block %d from %s, confirmed=%v by %s, %d bytes, %s, encoding %q, starts %q",
		w.Block, w.ReadFrom, w.Confirmed, w.ConfirmedBy, len(w.Body), w.ContentType, w.Encoding, w.Body[:24])
	assert.Equal(t, "gzip", w.Encoding, "this collection's values are stored gzipped")
	assert.NotEqual(t, []byte{0x1f, 0x8b}, w.Body[:2])
	assert.NotEmpty(t, w.ContentType)
	w2, err := r.Resolve(ctx, Request{Contract: "KT1EH8yKXkRoxNkULRB1dSuwhkKyi5LJH82o", Network: Mainnet, Key: "0DB"})
	require.NoError(t, err)
	t.Logf("0DB: block %d from %s, confirmed=%v, %d bytes, %s, starts %q",
		w2.Block, w2.ReadFrom, w2.Confirmed, len(w2.Body), w2.ContentType, w2.Body[:24])
	assert.Equal(t, "gzip", w2.Encoding)
	assert.Equal(t, "image/svg+xml", w2.ContentType)
	_, err = r.Resolve(ctx, Request{Contract: mandalaAddr, Network: Mainnet, Key: "no-such-key"})
	require.ErrorIs(t, err, ErrNotFound)
}
