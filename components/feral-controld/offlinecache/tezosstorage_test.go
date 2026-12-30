package offlinecache_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	dp1playlist "github.com/display-protocol/dp1-go/playlist"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"github.com/feral-file/ffos-user/components/feral-controld/contentpath"
	"github.com/feral-file/ffos-user/components/feral-controld/offlinecache"
	"github.com/feral-file/ffos-user/components/feral-controld/tezosstorage"
)

const tezosMandalaURI = "tezos-storage://KT1DKBvxiwDR7qazNuuxCxY2AaXnoytmDE7H.mainnet/contents"

type fakeTezosResolver struct {
	body        []byte
	contentType string
	err         error
	calls       atomic.Int32
	last        atomic.Value
}

func (r *fakeTezosResolver) Resolve(_ context.Context, req tezosstorage.Request) (*tezosstorage.Work, error) {
	r.calls.Add(1)
	r.last.Store(req)
	if r.err != nil {
		return nil, r.err
	}
	return &tezosstorage.Work{Contract: req.Contract, Network: req.Network, Key: req.Key,
		Block: 97, Body: r.body, ContentType: r.contentType, ReadFrom: "https://node.example"}, nil
}

func tezosSource(t *testing.T, uri string) string {
	t.Helper()
	ts, ok := contentpath.ParseTezosStorage(uri)
	require.True(t, ok, "ParseTezosStorage(%q)", uri)
	return ts.SourceURL()
}

func newTezosMaterializer(t *testing.T, store offlinecache.Store, r offlinecache.TezosStorageResolver) *offlinecache.DeviceLocalMaterializer {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	m := offlinecache.NewDeviceLocalMaterializer(offlinecache.DeviceLocalMaterializerConfig{
		Store: store, Logger: zaptest.NewLogger(t), Base: ctx, TezosStorage: r,
	})
	t.Cleanup(func() { cancel(); m.DrainForTest() })
	return m
}

func TestTezosStorageMaterializerWritesOneRecordAtTheSource(t *testing.T) {
	store, _ := newTestStore(t)
	source := tezosSource(t, tezosMandalaURI)
	resolver := &fakeTezosResolver{body: []byte(`{"name":"x"}`), contentType: "application/json"}
	m := newTezosMaterializer(t, store, resolver)

	items := []dp1playlist.PlaylistItem{{ID: "a", Source: source}, {ID: "b", Source: "https://cdn.example/x.png"}}
	require.Equal(t, 1, m.Ensure(context.Background(), items, 5*time.Second))

	// The resolver is asked the entry the URL names, nothing the player holds.
	req, _ := resolver.last.Load().(tezosstorage.Request)
	assert.Equal(t, tezosstorage.Request{Contract: "KT1DKBvxiwDR7qazNuuxCxY2AaXnoytmDE7H", Network: "mainnet", Key: "contents"}, req)

	rec, err := store.LoadItem(offlinecache.SourceKey(source))
	require.NoError(t, err)
	assert.True(t, rec.Automatic)
	assert.True(t, rec.Coverage.Complete)
	require.Len(t, rec.Resources, 1, "the source is the only URL stored; an origin root would be a sibling key's too")
	res := rec.Resources[0]
	assert.Equal(t, source, res.URL)
	assert.Equal(t, 200, res.Status)
	assert.Equal(t, "application/json", res.ContentType)
	assert.Equal(t, 2, res.BrowserPolicyVersion)

	// A second Ensure finds the record fresh and reads nothing.
	require.Equal(t, 1, m.Ensure(context.Background(), items, time.Second))
	assert.Equal(t, int32(1), resolver.calls.Load())
}

// A value with no type from the reader is HTML, as web3's default is.
func TestTezosStorageMaterializerDefaultsToHTML(t *testing.T) {
	store, _ := newTestStore(t)
	source := tezosSource(t, tezosMandalaURI)
	m := newTezosMaterializer(t, store, &fakeTezosResolver{body: []byte("<p>hi")})
	require.Equal(t, 1, m.Ensure(context.Background(), []dp1playlist.PlaylistItem{{ID: "a", Source: source}}, 5*time.Second))
	rec, err := store.LoadItem(offlinecache.SourceKey(source))
	require.NoError(t, err)
	assert.Equal(t, "text/html", rec.Resources[0].ContentType)
}

func TestTezosStorageMaterializerRefusesWhatTheReaderRefuses(t *testing.T) {
	for name, rerr := range map[string]error{
		"disagree": tezosstorage.ErrDisagree, "absent": tezosstorage.ErrNotFound, "too large": tezosstorage.ErrTooLarge,
	} {
		t.Run(name, func(t *testing.T) {
			store, _ := newTestStore(t)
			source := tezosSource(t, tezosMandalaURI)
			m := newTezosMaterializer(t, store, &fakeTezosResolver{err: rerr})
			require.Equal(t, 0, m.Ensure(context.Background(), []dp1playlist.PlaylistItem{{ID: "a", Source: source}}, 5*time.Second))
			_, err := store.LoadItem(offlinecache.SourceKey(source))
			assert.Error(t, err, "nothing is stored for a value that was refused")
		})
	}
	// An empty value is not a work.
	store, _ := newTestStore(t)
	source := tezosSource(t, tezosMandalaURI)
	m := newTezosMaterializer(t, store, &fakeTezosResolver{body: nil})
	require.Equal(t, 0, m.Ensure(context.Background(), []dp1playlist.PlaylistItem{{ID: "a", Source: source}}, 5*time.Second))
}

func TestTezosStorageClassIsDeviceHeld(t *testing.T) {
	assert.Equal(t, offlinecache.MediaClass("tezos-storage"), offlinecache.ClassTezosStorage)
	assert.True(t, offlinecache.IsDeviceHeldClass(offlinecache.ClassTezosStorage))
}
