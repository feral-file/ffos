package offlinecache_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	dp1playlist "github.com/display-protocol/dp1-go/playlist"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/feral-file/ffos-user/components/feral-controld/contentpath"
	"github.com/feral-file/ffos-user/components/feral-controld/ipfs"
	"github.com/feral-file/ffos-user/components/feral-controld/offlinecache"
)

const (
	ipfsCID    = "QmW4RJZRe81bNqPc24Pd4uuDG86PoiBiVkfZV5AwdfqNBi"
	ipfsCIDb32 = "bafybeidswufvlpcqy4yzsr5wbbvbippr4afxc2dyoo6th2istbmuuqyeye"
)

type fakeIPFS struct {
	mu    sync.Mutex
	files map[string]string
	err   error
	order []string
	gate  chan struct{}
	// full, when set, is asked before each read and may refuse it.
	full func() error
	// onFetch, when set, observes each fetch's context and ref query.
	onFetch func(ctx context.Context, query string)
}

func (f *fakeIPFS) Fetch(ctx context.Context, ref contentpath.IPFSRef, _, dir string) (*ipfs.Tree, error) {
	f.mu.Lock()
	f.order = append(f.order, ref.Query)
	err := f.err
	onFetch := f.onFetch
	f.mu.Unlock()
	if onFetch != nil {
		onFetch(ctx, ref.Query)
	}
	if f.gate != nil {
		select {
		case <-f.gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if err == nil && f.full != nil {
		err = f.full()
	}
	if err != nil {
		return nil, err
	}
	tree := &ipfs.Tree{Files: map[string]ipfs.File{}}
	for p, body := range f.files {
		disk := filepath.Join(dir, hex.EncodeToString([]byte(p))+"f")
		if err := os.WriteFile(disk, []byte(body), 0o600); err != nil {
			return nil, err
		}
		sum := sha256.Sum256([]byte(body))
		tree.Files[p] = ipfs.File{Disk: disk, Size: int64(len(body)), SHA256: hex.EncodeToString(sum[:]), ContentType: "text/html"}
	}
	return tree, nil
}

func (f *fakeIPFS) fetched() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.order...)
}

func ipfsLocal(t *testing.T, source string) string {
	t.Helper()
	local, ok := contentpath.IPFSLocalSource(source)
	require.True(t, ok)
	return local
}

func TestIPFSWorkIsStoredUnderItsAddress(t *testing.T) {
	store, _ := newTestStore(t)
	staging := filepath.Join(t.TempDir(), "incoming")
	require.NoError(t, os.MkdirAll(filepath.Join(staging, "left-by-a-crash"), 0o700))
	reader := &fakeIPFS{files: map[string]string{"index.html": "page", "lib/p5.js": "lib"}}
	m := newTestMaterializer(t, store, nil, offlinecache.DeviceLocalMaterializerConfig{IPFS: reader, StagingDir: staging})

	source := "https://ipfs.io/ipfs/" + ipfsCID + "/?fxhash=op"
	other := "https://ipfs.raribleuserdata.com/ipfs/" + ipfsCIDb32 + "?fxhash=op"
	items := []dp1playlist.PlaylistItem{{Source: source}, {Source: other}}
	start := time.Now()
	m.Ensure(t.Context(), items, 10*time.Second)
	assert.Less(t, time.Since(start), 5*time.Second, "a display request never waits for IPFS")
	assert.Equal(t, source, items[0].Source, "the caller's items are untouched")

	local := ipfsLocal(t, source)
	require.Eventually(t, func() bool { _, err := store.LoadItem(offlinecache.SourceKey(local)); return err == nil }, 5*time.Second, 10*time.Millisecond)
	rec, err := store.LoadItem(offlinecache.SourceKey(local))
	require.NoError(t, err)
	assert.Equal(t, local, rec.Item.Source, "the player checks the record names what it asked for")
	assert.True(t, rec.Automatic && rec.Coverage.Complete)
	for _, u := range []string{local, "https://" + ipfsCIDb32 + ".ipfs.invalid/lib/p5.js"} {
		res, ok := rec.ResourceByURL(u)
		require.True(t, ok, u)
		assert.Equal(t, 9999, res.FreshUntil.Year(), "content cannot go stale under its address")
		_, err := store.BlobSize(res.SHA256)
		require.NoError(t, err)
	}
	assert.Len(t, reader.fetched(), 1, "two gateways, one work")

	m.Ensure(t.Context(), items, 0)
	m.DrainForTest()
	assert.Len(t, reader.fetched(), 1, "a stored work is not fetched again")
	left, err := os.ReadDir(staging)
	require.NoError(t, err)
	assert.Empty(t, left, "staged files are gone, the last run's included")

	// What the player reads: an online plan that has not lapsed.
	raw, err := os.ReadFile(filepath.Join(storeRoot(t, store), "items", offlinecache.SourceKey(local)+".json"))
	require.NoError(t, err)
	var saved struct {
		Replay struct {
			Online, Offline, Web string
			OnlineUntil          int64
		} `json:"replayV1"`
	}
	require.NoError(t, json.Unmarshal(raw, &saved))
	assert.Equal(t, "mixed", saved.Replay.Online)
	assert.Equal(t, "mixed", saved.Replay.Offline)
	assert.Equal(t, "allow", saved.Replay.Web)
	assert.Greater(t, saved.Replay.OnlineUntil, time.Now().AddDate(100, 0, 0).Unix())
}

func storeRoot(t *testing.T, store offlinecache.Store) string {
	t.Helper()
	return filepath.Dir(filepath.Dir(store.BlobPath("00")))
}

// A work the user downloaded is filed under its own source and keeps playing
// from there.
func TestIPFSDownloadedWorkKeepsItsOwnCopy(t *testing.T) {
	store, _ := newTestStore(t)
	reader := &fakeIPFS{files: map[string]string{"": "x"}}
	m := newTestMaterializer(t, store, nil, offlinecache.DeviceLocalMaterializerConfig{IPFS: reader, StagingDir: t.TempDir()})
	kept, captured := "https://ipfs.io/ipfs/"+ipfsCID+"/kept.png", "https://ipfs.io/ipfs/"+ipfsCID+"/captured.png"
	require.NoError(t, store.SaveItem(&offlinecache.ItemRecord{Item: dp1playlist.PlaylistItem{Source: kept}}))
	require.NoError(t, store.SaveItem(&offlinecache.ItemRecord{Automatic: true, Item: dp1playlist.PlaylistItem{Source: captured}}))
	_, ok := m.LocalSource(kept)
	assert.False(t, ok)
	local, ok := m.LocalSource(captured)
	assert.True(t, ok, "a copy the device captured by itself from a gateway is not the user's")
	assert.Equal(t, ipfsLocal(t, captured), local)
	_, ok = m.LocalSource("https://example.org/a.png")
	assert.False(t, ok)
}

func TestIPFSWorksAreFetchedInPlayOrder(t *testing.T) {
	store, _ := newTestStore(t)
	reader := &fakeIPFS{files: map[string]string{"index.html": "x"}, gate: make(chan struct{})}
	m := newTestMaterializer(t, store, nil, offlinecache.DeviceLocalMaterializerConfig{IPFS: reader, StagingDir: t.TempDir()})
	var items []dp1playlist.PlaylistItem
	for _, q := range []string{"a", "b", "c", "d", "e", "f"} {
		items = append(items, dp1playlist.PlaylistItem{Source: "ipfs://" + ipfsCID + "/?" + q})
	}
	m.Ensure(t.Context(), items, 0)
	require.Eventually(t, func() bool { return len(reader.fetched()) == 3 }, 5*time.Second, 5*time.Millisecond)
	assert.ElementsMatch(t, []string{"a", "b", "c"}, reader.fetched())

	m.Prioritize(items, 4, "") // the viewer jumped to e
	for i, want := range []string{"e", "f", "d"} {
		reader.gate <- struct{}{}
		require.Eventually(t, func() bool { return len(reader.fetched()) == 4+i }, 5*time.Second, 5*time.Millisecond)
		assert.Equal(t, want, reader.fetched()[3+i])
	}
	close(reader.gate)
}

// Three reads that never finish hold every ordinary slot. The work the viewer
// selects still starts, in the slot kept for it (feral-file#3673).
func TestIPFSSelectedWorkStartsBehindStalledReads(t *testing.T) {
	store, _ := newTestStore(t)
	reader := &fakeIPFS{files: map[string]string{"index.html": "x"}, gate: make(chan struct{})}
	m := newTestMaterializer(t, store, nil, offlinecache.DeviceLocalMaterializerConfig{IPFS: reader, StagingDir: t.TempDir()})
	var items []dp1playlist.PlaylistItem
	for _, q := range []string{"a", "b", "c", "d", "e", "f"} {
		items = append(items, dp1playlist.PlaylistItem{Source: "ipfs://" + ipfsCID + "/?" + q})
	}
	m.Ensure(t.Context(), items, 0)
	require.Eventually(t, func() bool { return len(reader.fetched()) == 3 }, 5*time.Second, 5*time.Millisecond)

	m.Prioritize(items, 4, "") // the viewer jumped to e; a, b and c are stalled
	require.Eventually(t, func() bool { return len(reader.fetched()) == 4 }, 5*time.Second, 5*time.Millisecond)
	assert.Equal(t, "e", reader.fetched()[3])
	close(reader.gate)
}

// The list the player reports can be the one of the work on screen, from
// before a playlist update: the selected work is at another place in it, or
// not in it. It goes first all the same (PR #294 review F2).
func TestIPFSSelectionIsFoundBySourceNotByIndex(t *testing.T) {
	work := func(q string) dp1playlist.PlaylistItem {
		return dp1playlist.PlaylistItem{Source: "ipfs://" + ipfsCID + "/?" + q}
	}
	onScreen := dp1playlist.PlaylistItem{Source: "https://example.org/a.png"}
	before := []dp1playlist.PlaylistItem{onScreen, work("b"), work("c"), work("d"), work("e"), work("f")}
	for _, tc := range []struct{ name, selected string }{
		{"at another place in the reported list", "f"},
		{"not in the reported list", "g"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, _ := newTestStore(t)
			reader := &fakeIPFS{files: map[string]string{"index.html": "x"}, gate: make(chan struct{})}
			m := newTestMaterializer(t, store, nil, offlinecache.DeviceLocalMaterializerConfig{IPFS: reader, StagingDir: t.TempDir()})
			// The update dropped the work on screen and added g.
			m.Ensure(t.Context(), []dp1playlist.PlaylistItem{work("b"), work("c"), work("d"), work("e"), work("f"), work("g")}, 0)
			require.Eventually(t, func() bool { return len(reader.fetched()) == 3 }, 5*time.Second, 5*time.Millisecond)

			m.Prioritize(before, 0, work(tc.selected).Source)
			require.Eventually(t, func() bool { return len(reader.fetched()) == 4 }, 5*time.Second, 5*time.Millisecond)
			assert.Equal(t, tc.selected, reader.fetched()[3])
			// The next status says the same; the read is left alone.
			m.Prioritize(before, 0, work(tc.selected).Source)
			time.Sleep(50 * time.Millisecond)
			assert.Len(t, reader.fetched(), 4)
			close(reader.gate)
			m.DrainForTest()
		})
	}
}

// The viewer selects a second work while the first selected one is still
// being read and every ordinary slot is stalled. The first gives the kept
// slot up, the second starts at once, and the first is read again later
// (feral-file#3673, PR #294 review F1).
func TestIPFSKeptSlotFollowsTheSelection(t *testing.T) {
	store, _ := newTestStore(t)
	reader := &fakeIPFS{files: map[string]string{"index.html": "x"}, gate: make(chan struct{})}
	m := newTestMaterializer(t, store, nil, offlinecache.DeviceLocalMaterializerConfig{IPFS: reader, StagingDir: t.TempDir()})
	var items []dp1playlist.PlaylistItem
	for _, q := range []string{"a", "b", "c", "d", "e", "f"} {
		items = append(items, dp1playlist.PlaylistItem{Source: "ipfs://" + ipfsCID + "/?" + q})
	}
	m.Ensure(t.Context(), items, 0)
	require.Eventually(t, func() bool { return len(reader.fetched()) == 3 }, 5*time.Second, 5*time.Millisecond)
	m.Prioritize(items, 4, "") // e takes the kept slot
	require.Eventually(t, func() bool { return len(reader.fetched()) == 4 }, 5*time.Second, 5*time.Millisecond)

	m.Prioritize(items, 5, "") // f: no read has finished
	require.Eventually(t, func() bool { return len(reader.fetched()) == 5 }, 5*time.Second, 5*time.Millisecond)
	assert.Equal(t, "f", reader.fetched()[4])

	close(reader.gate)
	m.DrainForTest()
	require.Eventually(t, func() bool { return len(reader.fetched()) == 7 }, 5*time.Second, 5*time.Millisecond)
	m.DrainForTest()
	assert.ElementsMatch(t, []string{"a", "b", "c", "d", "e", "e", "f"}, reader.fetched(), "e is read again after giving its slot up")
	for _, item := range items {
		_, err := store.LoadItem(offlinecache.SourceKey(ipfsLocal(t, item.Source)))
		assert.NoError(t, err, item.Source)
	}
}

// A work that failed waits to be retried, up to half an hour. Selecting it
// tries it again at once, and not a second time inside the window.
func TestIPFSSelectingAFailedWorkRetriesItNow(t *testing.T) {
	store, _ := newTestStore(t)
	reader := &fakeIPFS{files: map[string]string{"index.html": "x"}, err: errors.New("the node is not up yet")}
	m := newTestMaterializer(t, store, nil, offlinecache.DeviceLocalMaterializerConfig{IPFS: reader, StagingDir: t.TempDir()})
	items := []dp1playlist.PlaylistItem{{Source: "ipfs://" + ipfsCID + "/?a"}, {Source: "ipfs://" + ipfsCID + "/?b"}}
	m.Ensure(t.Context(), items, 0)
	require.Eventually(t, func() bool { return len(reader.fetched()) == 2 }, 5*time.Second, 5*time.Millisecond)
	m.DrainForTest()

	m.Prioritize(items, 1, "") // the viewer selects b, 15 s before its retry
	require.Eventually(t, func() bool { return len(reader.fetched()) == 3 }, 5*time.Second, 5*time.Millisecond)
	assert.Equal(t, "b", reader.fetched()[2])
	m.DrainForTest()

	m.Prioritize(items, 0, "")
	require.Eventually(t, func() bool { return len(reader.fetched()) == 4 }, 5*time.Second, 5*time.Millisecond)
	m.DrainForTest()
	m.Prioritize(items, 1, "") // b again, inside the window
	time.Sleep(100 * time.Millisecond)
	assert.Equal(t, []string{"b", "a"}, reader.fetched()[2:], "b is not read a third time")
}

// A list replaced by one of the same length, at the same position, ranks the
// waiting reads again.
func TestIPFSPriorityFollowsAReplacedList(t *testing.T) {
	store, _ := newTestStore(t)
	reader := &fakeIPFS{files: map[string]string{"index.html": "x"}, gate: make(chan struct{})}
	m := newTestMaterializer(t, store, nil, offlinecache.DeviceLocalMaterializerConfig{IPFS: reader, StagingDir: t.TempDir()})
	list := func(qs ...string) (items []dp1playlist.PlaylistItem) {
		for _, q := range qs {
			items = append(items, dp1playlist.PlaylistItem{Source: "ipfs://" + ipfsCID + "/?" + q})
		}
		return items
	}
	first := list("a", "b", "c", "d", "e", "f")
	m.Ensure(t.Context(), first, 0)
	// Selected before it has a slot, a would take the kept one: four reads.
	require.Eventually(t, func() bool { return len(reader.fetched()) == 3 }, 5*time.Second, 5*time.Millisecond)
	m.Prioritize(first, 0, "")
	assert.ElementsMatch(t, []string{"a", "b", "c"}, reader.fetched())

	second := list("f", "b", "c", "e", "d", "a")
	m.Ensure(t.Context(), second, 0)
	m.Prioritize(second, 0, "")
	require.Eventually(t, func() bool { return len(reader.fetched()) == 4 }, 5*time.Second, 5*time.Millisecond)
	assert.Equal(t, "f", reader.fetched()[3], "the work now first goes next")
	close(reader.gate)
}

// A cast that is refused after Ensure saw it leaves the reads of the list on
// screen running. Once the player takes a new list, the old reads stop.
func TestIPFSRefusedCastKeepsTheListOnScreen(t *testing.T) {
	list := func(qs ...string) (items []dp1playlist.PlaylistItem) {
		for _, q := range qs {
			items = append(items, dp1playlist.PlaylistItem{Source: "ipfs://" + ipfsCID + "/?" + q})
		}
		return items
	}
	for _, taken := range []bool{false, true} {
		store, _ := newTestStore(t)
		reader := &fakeIPFS{files: map[string]string{"index.html": "x"}, gate: make(chan struct{})}
		m := newTestMaterializer(t, store, nil, offlinecache.DeviceLocalMaterializerConfig{IPFS: reader, StagingDir: t.TempDir()})
		shown := list("a", "b", "c", "d", "e", "f")
		m.Ensure(t.Context(), shown, 0)
		// Selected before it has a slot, a would take the kept one: four reads.
		require.Eventually(t, func() bool { return len(reader.fetched()) == 3 }, 5*time.Second, 5*time.Millisecond)
		m.Prioritize(shown, 0, "")
		cast := []dp1playlist.PlaylistItem{{Source: "https://example.org/dead.png"}}
		if taken {
			cast = list("new")
		}
		m.Ensure(t.Context(), cast, 0)
		if taken {
			m.Prioritize(cast, 0, "")
		}
		close(reader.gate)
		m.DrainForTest()
		if taken {
			assert.ElementsMatch(t, []string{"a", "b", "c", "new"}, reader.fetched(), "the player took the new list")
		} else {
			assert.ElementsMatch(t, []string{"a", "b", "c", "d", "e", "f"}, reader.fetched(), "the cast was refused")
		}
	}
}

// Reads still queued when the playlist changes are dropped, so the new one
// does not wait behind them.
func TestIPFSQueueFollowsThePlaylist(t *testing.T) {
	store, _ := newTestStore(t)
	reader := &fakeIPFS{files: map[string]string{"index.html": "x"}, gate: make(chan struct{})}
	m := newTestMaterializer(t, store, nil, offlinecache.DeviceLocalMaterializerConfig{IPFS: reader, StagingDir: t.TempDir()})
	list := func(qs ...string) (items []dp1playlist.PlaylistItem) {
		for _, q := range qs {
			items = append(items, dp1playlist.PlaylistItem{Source: "ipfs://" + ipfsCID + "/?" + q})
		}
		return items
	}
	m.Ensure(t.Context(), list("a", "b", "c", "old1", "old2"), 0)
	require.Eventually(t, func() bool { return len(reader.fetched()) == 3 }, 5*time.Second, 5*time.Millisecond)
	m.Ensure(t.Context(), list("new"), 0)
	close(reader.gate)
	m.DrainForTest()
	assert.ElementsMatch(t, []string{"a", "b", "c", "new"}, reader.fetched())
}

func TestIPFSFailureIsTriedAgainWhileItCouldWork(t *testing.T) {
	restore := offlinecache.SetIPFSRetryDelaysForTest(20 * time.Millisecond)
	defer restore()
	for name, tc := range map[string]struct {
		err   error
		again bool
	}{
		"nobody answered":   {ipfs.ErrStalled, true},
		"the node is down":  {errors.New("connection refused"), true},
		"nothing to open":   {ipfs.ErrNotFound, false},
		"over every limit":  {ipfs.ErrTooLarge, false},
		"disk full for now": {ipfs.ErrDiskFull, true},
	} {
		t.Run(name, func(t *testing.T) {
			store, _ := newTestStore(t)
			reader := &fakeIPFS{files: map[string]string{"index.html": "x"}, err: tc.err}
			m := newTestMaterializer(t, store, nil, offlinecache.DeviceLocalMaterializerConfig{IPFS: reader, StagingDir: t.TempDir()})
			source := "ipfs://" + ipfsCID + "/"
			m.Ensure(t.Context(), []dp1playlist.PlaylistItem{{Source: source}}, 0)
			require.Eventually(t, func() bool { return len(reader.fetched()) > 0 }, 5*time.Second, time.Millisecond)
			reader.mu.Lock()
			reader.err = nil
			reader.mu.Unlock()
			stored := func() bool { _, err := store.LoadItem(offlinecache.SourceKey(ipfsLocal(t, source))); return err == nil }
			if tc.again {
				require.Eventually(t, stored, 5*time.Second, 5*time.Millisecond)
			} else {
				time.Sleep(150 * time.Millisecond)
				assert.False(t, stored())
				assert.Len(t, reader.fetched(), 1)
			}
		})
	}
}

// A retry that comes due after a later cast stored the work reads nothing.
func TestIPFSRetryAfterTheWorkArrivedReadsNothing(t *testing.T) {
	restore := offlinecache.SetIPFSRetryDelaysForTest(300 * time.Millisecond)
	defer restore()
	store, _ := newTestStore(t)
	reader := &fakeIPFS{files: map[string]string{"index.html": "x"}, err: errors.New("connection refused")}
	m := newTestMaterializer(t, store, nil, offlinecache.DeviceLocalMaterializerConfig{IPFS: reader, StagingDir: t.TempDir()})
	source := "ipfs://" + ipfsCID + "/"
	items := []dp1playlist.PlaylistItem{{Source: source}}
	m.Ensure(t.Context(), items, 0)
	require.Eventually(t, func() bool { return len(reader.fetched()) == 1 }, 5*time.Second, time.Millisecond)
	reader.mu.Lock()
	reader.err = nil
	reader.mu.Unlock()
	stored := func() bool { _, err := store.LoadItem(offlinecache.SourceKey(ipfsLocal(t, source))); return err == nil }
	// The cast again, before the retry is due: this read stores the work.
	require.Eventually(t, func() bool { m.Ensure(t.Context(), items, 0); return stored() }, 5*time.Second, 10*time.Millisecond)
	time.Sleep(600 * time.Millisecond)
	m.DrainForTest()
	assert.Len(t, reader.fetched(), 2, "the retry found the stored copy")
}

// A full disk gives way to the work on the playlist, oldest played first, and
// only as far as it has to (PR #606 review F2).
func TestIPFSMakesRoomByDroppingOlderWorks(t *testing.T) {
	store, _ := newTestStore(t)
	reader := &fakeIPFS{files: map[string]string{"index.html": "0123456789"}}
	m := newTestMaterializer(t, store, nil, offlinecache.DeviceLocalMaterializerConfig{IPFS: reader, StagingDir: t.TempDir()})
	source := func(q string) string { return "ipfs://" + ipfsCID + "/?" + q }
	has := func(q string) bool {
		_, err := store.LoadItem(offlinecache.SourceKey(ipfsLocal(t, source(q))))
		return err == nil
	}
	for _, q := range []string{"oldest", "older", "shown"} {
		m.Ensure(t.Context(), []dp1playlist.PlaylistItem{{Source: source(q)}}, 0)
		m.DrainForTest()
		require.True(t, has(q))
	}
	reader.full = func() error {
		if has("oldest") {
			return &ipfs.DiskFullError{Need: 10}
		}
		return nil
	}
	m.Ensure(t.Context(), []dp1playlist.PlaylistItem{{Source: source("shown")}, {Source: source("new")}}, 0)
	m.DrainForTest()
	assert.True(t, has("new"), "without waiting for a retry")
	assert.False(t, has("oldest"))
	assert.True(t, has("older"), "no more than needed")

	reader.full = func() error { return &ipfs.DiskFullError{Need: 1 << 40} }
	m.Ensure(t.Context(), []dp1playlist.PlaylistItem{{Source: source("shown")}, {Source: source("new")}, {Source: source("huge")}}, 0)
	m.DrainForTest()
	assert.True(t, has("shown") && has("new"), "the playlist's own works are never dropped")
	assert.False(t, has("huge"))
}

// RetryNow does not wait out a pending retry's delay.
func TestIPFSRetryNowBringsTheRetryForward(t *testing.T) {
	restore := offlinecache.SetIPFSRetryDelaysForTest(time.Hour)
	defer restore()
	store, _ := newTestStore(t)
	reader := &fakeIPFS{files: map[string]string{"index.html": "x"}, err: errors.New("ipfs: no data arrived")}
	m := newTestMaterializer(t, store, nil, offlinecache.DeviceLocalMaterializerConfig{IPFS: reader, StagingDir: t.TempDir()})
	source := "ipfs://" + ipfsCID + "/"
	m.Ensure(t.Context(), []dp1playlist.PlaylistItem{{Source: source}}, 0)
	m.DrainForTest()
	require.Len(t, reader.fetched(), 1)
	reader.mu.Lock()
	reader.err = nil
	reader.mu.Unlock()

	m.RetryNow()
	require.Eventually(t, func() bool {
		_, err := store.LoadItem(offlinecache.SourceKey(ipfsLocal(t, source)))
		return err == nil
	}, 5*time.Second, 10*time.Millisecond, "read again at once, not in an hour")
	m.RetryNow()
	m.DrainForTest()
	assert.Len(t, reader.fetched(), 2, "a retry that has run is not run again")
}

// peeringIPFS is a node whose permanent peers come and go.
type peeringIPFS struct {
	*fakeIPFS
	peers atomic.Pointer[[]string]
	down  atomic.Bool
}

func (p *peeringIPFS) PeeringConnected(context.Context) ([]string, error) {
	if p.down.Load() {
		return nil, errors.New("ipfs: asking the node: connection refused")
	}
	return *p.peers.Load(), nil
}

func (p *peeringIPFS) set(ids ...string) { p.peers.Store(&ids) }

// The node reconnecting to Feral File's node, or coming back itself, retries
// the reads that wait; a peer that stays connected does not.
func TestIPFSPeerThatConnectsRetriesWaitingReads(t *testing.T) {
	restore := offlinecache.SetIPFSRetryDelaysForTest(time.Hour)
	defer restore()
	restorePoll := offlinecache.SetIPFSPeeringPollForTest(5 * time.Millisecond)
	defer restorePoll()
	defer offlinecache.SetIPFSPeerRetryEveryForTest(0)()
	store, _ := newTestStore(t)
	reader := &peeringIPFS{fakeIPFS: &fakeIPFS{files: map[string]string{"index.html": "x"}, err: errors.New("ipfs: no data arrived")}}
	reader.set("ff")
	m := newTestMaterializer(t, store, nil, offlinecache.DeviceLocalMaterializerConfig{IPFS: reader, StagingDir: t.TempDir()})
	source := func(q string) string { return "ipfs://" + ipfsCID + "/?" + q }
	stored := func(q string) bool {
		_, err := store.LoadItem(offlinecache.SourceKey(ipfsLocal(t, source(q))))
		return err == nil
	}
	// The first look finds the peer as new, as it does when the node returns.
	time.Sleep(30 * time.Millisecond)
	items := []dp1playlist.PlaylistItem{{Source: source("a")}}
	m.Ensure(t.Context(), items, 0)
	m.DrainForTest()
	require.Len(t, reader.fetched(), 1)

	time.Sleep(50 * time.Millisecond)
	assert.Len(t, reader.fetched(), 1, "a peer that stays connected retries nothing")

	reader.set()
	time.Sleep(50 * time.Millisecond)
	reader.mu.Lock()
	reader.err = nil
	reader.mu.Unlock()
	reader.set("ff")
	require.Eventually(t, func() bool { return stored("a") }, 5*time.Second, 5*time.Millisecond, "the peer reconnected")

	reader.mu.Lock()
	reader.err = errors.New("ipfs: asking the node: connection refused")
	reader.mu.Unlock()
	items = []dp1playlist.PlaylistItem{{Source: source("a")}, {Source: source("b")}}
	m.Ensure(t.Context(), items, 0)
	m.DrainForTest()
	reader.down.Store(true)
	time.Sleep(50 * time.Millisecond)
	reader.mu.Lock()
	reader.err = nil
	reader.mu.Unlock()
	reader.down.Store(false)
	require.Eventually(t, func() bool { return stored("b") }, 5*time.Second, 5*time.Millisecond, "the node came back")
}

// A retry that falls due while the failed read is still ending starts a new
// read, not joins the old one (PR #286 review F1).
func TestIPFSRetryDueAtOnceStartsANewRead(t *testing.T) {
	restore := offlinecache.SetIPFSRetryDelaysForTest(0)
	defer restore()
	defer offlinecache.SlowJobEndingForTest(50 * time.Millisecond)()
	store, _ := newTestStore(t)
	var failures atomic.Int32
	reader := &fakeIPFS{files: map[string]string{"index.html": "x"}}
	reader.full = func() error {
		if failures.Add(1) == 1 {
			return errors.New("ipfs: no data arrived")
		}
		return nil
	}
	m := newTestMaterializer(t, store, nil, offlinecache.DeviceLocalMaterializerConfig{IPFS: reader, StagingDir: t.TempDir()})
	source := "ipfs://" + ipfsCID + "/"
	m.Ensure(t.Context(), []dp1playlist.PlaylistItem{{Source: source}}, 0)
	require.Eventually(t, func() bool {
		_, err := store.LoadItem(offlinecache.SourceKey(ipfsLocal(t, source)))
		return err == nil
	}, 5*time.Second, time.Millisecond)
}

// A peer that drops and redials every few seconds brings the retries forward
// once, not on every redial.
func TestIPFSPeerThatKeepsRedialingRetriesOnce(t *testing.T) {
	restore := offlinecache.SetIPFSRetryDelaysForTest(time.Hour)
	defer restore()
	defer offlinecache.SetIPFSPeeringPollForTest(5 * time.Millisecond)()
	defer offlinecache.SetIPFSPeerRetryEveryForTest(time.Hour)()
	store, _ := newTestStore(t)
	reader := &peeringIPFS{fakeIPFS: &fakeIPFS{files: map[string]string{"index.html": "x"}, err: errors.New("ipfs: no data arrived")}}
	reader.set()
	m := newTestMaterializer(t, store, nil, offlinecache.DeviceLocalMaterializerConfig{IPFS: reader, StagingDir: t.TempDir()})
	time.Sleep(30 * time.Millisecond)
	m.Ensure(t.Context(), []dp1playlist.PlaylistItem{{Source: "ipfs://" + ipfsCID + "/"}}, 0)
	m.DrainForTest()
	require.Len(t, reader.fetched(), 1)

	reader.set("ff")
	require.Eventually(t, func() bool { return len(reader.fetched()) == 2 }, 5*time.Second, 5*time.Millisecond, "the first reconnection retries")
	m.DrainForTest()
	for range 5 {
		reader.set()
		time.Sleep(20 * time.Millisecond)
		reader.set("ff")
		time.Sleep(20 * time.Millisecond)
	}
	m.DrainForTest()
	assert.Len(t, reader.fetched(), 2, "later reconnections within the hour retry nothing")
}

// A reconnection inside the window is not lost: once the window ends, with the
// peer still there, the waiting reads start (PR #287 review F1).
func TestIPFSPeerBackInsideTheWindowRetriesWhenItEnds(t *testing.T) {
	restore := offlinecache.SetIPFSRetryDelaysForTest(time.Hour)
	defer restore()
	defer offlinecache.SetIPFSPeeringPollForTest(5 * time.Millisecond)()
	defer offlinecache.SetIPFSPeerRetryEveryForTest(300 * time.Millisecond)()
	store, _ := newTestStore(t)
	reader := &peeringIPFS{fakeIPFS: &fakeIPFS{files: map[string]string{"index.html": "x"}, err: errors.New("ipfs: no data arrived")}}
	reader.set()
	m := newTestMaterializer(t, store, nil, offlinecache.DeviceLocalMaterializerConfig{IPFS: reader, StagingDir: t.TempDir()})
	time.Sleep(30 * time.Millisecond)
	source := "ipfs://" + ipfsCID + "/"
	m.Ensure(t.Context(), []dp1playlist.PlaylistItem{{Source: source}}, 0)
	m.DrainForTest()

	reader.set("ff")
	require.Eventually(t, func() bool { return len(reader.fetched()) == 2 }, 5*time.Second, 5*time.Millisecond, "the first reconnection retries")
	m.DrainForTest()
	reader.mu.Lock()
	reader.err = nil
	reader.mu.Unlock()
	reader.set()
	time.Sleep(20 * time.Millisecond)
	reader.set("ff") // back inside the window, and stays
	time.Sleep(100 * time.Millisecond)
	assert.Len(t, reader.fetched(), 2, "not inside the window")
	require.Eventually(t, func() bool {
		_, err := store.LoadItem(offlinecache.SourceKey(ipfsLocal(t, source)))
		return err == nil
	}, 5*time.Second, 5*time.Millisecond, "when the window ends")
}

func ipfsList(qs ...string) (items []dp1playlist.PlaylistItem) {
	for _, q := range qs {
		items = append(items, dp1playlist.PlaylistItem{Source: "ipfs://" + ipfsCID + "/?" + q})
	}
	return items
}

// The refresher calls Ensure every few minutes. A work that failed is read
// again by its own retry only, and one that can never be stored not at all,
// until the viewer casts it again.
func TestIPFSRefresherLeavesFailedWorksAlone(t *testing.T) {
	defer offlinecache.SetIPFSRetryDelaysForTest(time.Hour)()
	for name, err := range map[string]error{"nobody answered": ipfs.ErrStalled, "over every limit": ipfs.ErrTooLarge} {
		t.Run(name, func(t *testing.T) {
			store, _ := newTestStore(t)
			reader := &fakeIPFS{err: err}
			m := newTestMaterializer(t, store, nil, offlinecache.DeviceLocalMaterializerConfig{IPFS: reader, StagingDir: t.TempDir()})
			for range 5 {
				m.Ensure(t.Context(), ipfsList("a"), 0)
				m.DrainForTest()
			}
			assert.Len(t, reader.fetched(), 1)
			m.ForgetFailures() // a cast
			m.Ensure(t.Context(), ipfsList("a"), 0)
			m.DrainForTest()
			assert.Len(t, reader.fetched(), 2)

			// Off the list and back: a new playlist starts afresh.
			m.Ensure(t.Context(), ipfsList("other"), 0)
			m.DrainForTest()
			m.Ensure(t.Context(), ipfsList("a"), 0)
			m.DrainForTest()
			assert.Len(t, reader.fetched(), 4)
		})
	}
}

// Works nobody will watch give their slots up at once, however long they take.
func TestIPFSNewPlaylistEndsRunningReads(t *testing.T) {
	store, _ := newTestStore(t)
	reader := &fakeIPFS{files: map[string]string{"index.html": "x"}, gate: make(chan struct{})}
	m := newTestMaterializer(t, store, nil, offlinecache.DeviceLocalMaterializerConfig{IPFS: reader, StagingDir: t.TempDir()})
	m.Ensure(t.Context(), ipfsList("a", "b", "c"), 0)
	require.Eventually(t, func() bool { return len(reader.fetched()) == 3 }, 5*time.Second, time.Millisecond)
	m.Ensure(t.Context(), ipfsList("new"), 0) // the gate stays shut: a, b and c never finish
	require.Eventually(t, func() bool { return len(reader.fetched()) == 4 }, 5*time.Second, time.Millisecond)
	assert.Equal(t, "new", reader.fetched()[3])
	close(reader.gate)
	m.DrainForTest()
	_, err := store.LoadItem(offlinecache.SourceKey(ipfsLocal(t, ipfsList("a")[0].Source)))
	assert.Error(t, err)
}

// A work whose read is being ended when the viewer casts it again is read.
func TestIPFSWorkCastAgainWhileItsReadEnds(t *testing.T) {
	defer offlinecache.SlowJobEndingForTest(50 * time.Millisecond)()
	store, _ := newTestStore(t)
	reader := &fakeIPFS{files: map[string]string{"index.html": "x"}, gate: make(chan struct{})}
	m := newTestMaterializer(t, store, nil, offlinecache.DeviceLocalMaterializerConfig{IPFS: reader, StagingDir: t.TempDir()})
	m.Ensure(t.Context(), ipfsList("a"), 0)
	require.Eventually(t, func() bool { return len(reader.fetched()) == 1 }, 5*time.Second, time.Millisecond)
	m.Ensure(t.Context(), ipfsList("b"), 0)
	m.Ensure(t.Context(), ipfsList("a"), 0)
	close(reader.gate)
	require.Eventually(t, func() bool {
		_, err := store.LoadItem(offlinecache.SourceKey(ipfsLocal(t, ipfsList("a")[0].Source)))
		return err == nil
	}, 5*time.Second, time.Millisecond)
}

// The work the player waits for is read even when no display request and no
// playlist pass asked for it.
func TestIPFSSelectedWorkIsReadWithoutADisplayRequest(t *testing.T) {
	defer offlinecache.SetIPFSRetryDelaysForTest(time.Hour)()
	list := ipfsList("a", "b")
	next := ipfsList("tomorrow")[0].Source
	for name, tc := range map[string]struct {
		loading string
		want    []string
	}{
		"a restored cast":            {list[0].Source, []string{"a", "b"}},
		"the next day, not in items": {next, []string{"tomorrow"}},
		"nothing is loading":         {"", nil},
		"a work of no IPFS address":  {"https://example.org/a.png", nil},
	} {
		t.Run(name, func(t *testing.T) {
			store, _ := newTestStore(t)
			reader := &fakeIPFS{files: map[string]string{"index.html": "x"}}
			m := newTestMaterializer(t, store, nil, offlinecache.DeviceLocalMaterializerConfig{IPFS: reader, StagingDir: t.TempDir()})
			for range 3 { // every status poll
				m.Prioritize(list, 0, tc.loading)
				m.DrainForTest()
			}
			assert.ElementsMatch(t, tc.want, reader.fetched())
			if tc.loading == next {
				_, err := store.LoadItem(offlinecache.SourceKey(ipfsLocal(t, next)))
				assert.NoError(t, err)
			}
		})
	}
	t.Run("a failed read is left to its retry", func(t *testing.T) {
		store, _ := newTestStore(t)
		reader := &fakeIPFS{err: ipfs.ErrStalled}
		m := newTestMaterializer(t, store, nil, offlinecache.DeviceLocalMaterializerConfig{IPFS: reader, StagingDir: t.TempDir()})
		for range 4 {
			m.Prioritize(ipfsList("a"), 0, next)
			m.DrainForTest()
		}
		assert.LessOrEqual(t, len(reader.fetched()), 2, "at most the read and the one retry selecting it brings forward")
	})
}

func TestIPFSForegroundSignalFollowsSelection(t *testing.T) {
	store, _ := newTestStore(t)
	var mu sync.Mutex
	signals := map[string]<-chan struct{}{}
	gate := make(chan struct{})
	reader := &fakeIPFS{
		files: map[string]string{"index.html": "x"},
		gate:  gate,
		onFetch: func(ctx context.Context, query string) {
			mu.Lock()
			signals[query] = ipfs.ForegroundSignal(ctx)
			mu.Unlock()
		},
	}
	m := newTestMaterializer(t, store, nil, offlinecache.DeviceLocalMaterializerConfig{IPFS: reader, StagingDir: t.TempDir()})
	list := ipfsList("a", "b")
	// Live display request passes WithOpening with wait == 0 for IPFS (as
	// commandrouter.deviceLocalOpening does): Ensure returns immediately without
	// blocking yet foregrounds items[0] right away while leaving items[1]
	// backgrounded until Prioritize selects it.
	assert.Zero(t, m.Ensure(offlinecache.WithOpening(t.Context()), list, 0))
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return signals["a"] != nil && signals["b"] != nil
	}, 5*time.Second, time.Millisecond)

	mu.Lock()
	sigA := signals["a"]
	sigB := signals["b"]
	mu.Unlock()

	// Opening work "a" is foregrounded immediately; background "b" is not.
	select {
	case <-sigA:
	default:
		t.Fatal("opening work should start foregrounded")
	}
	select {
	case <-sigB:
		t.Fatal("background work should not start foregrounded")
	default:
	}

	// Selecting "b" mid-flight closes its foreground signal so hedging starts.
	m.Prioritize(list, 1, list[1].Source)
	select {
	case <-sigB:
	case <-time.After(time.Second):
		t.Fatal("promoting background work should close its foreground signal")
	}

	close(gate)
	m.DrainForTest()

	// When item 0 is an ordinary HTTP work and item 1 is IPFS, WithOpening must
	// not foreground the non-opening IPFS work at rank 1.
	gate2 := make(chan struct{})
	var sigLater <-chan struct{}
	var sigMu sync.Mutex
	reader2 := &fakeIPFS{
		files: map[string]string{"index.html": "x"},
		gate:  gate2,
		onFetch: func(ctx context.Context, _ string) {
			sigMu.Lock()
			sigLater = ipfs.ForegroundSignal(ctx)
			sigMu.Unlock()
		},
	}
	m2 := newTestMaterializer(t, store, nil, offlinecache.DeviceLocalMaterializerConfig{IPFS: reader2, StagingDir: t.TempDir()})
	mixed := []dp1playlist.PlaylistItem{
		{ID: "http-0", Source: "https://example.org/work.png"},
		ipfsList("later")[0],
	}
	assert.Zero(t, m2.Ensure(offlinecache.WithOpening(t.Context()), mixed, 0))
	require.Eventually(t, func() bool {
		sigMu.Lock()
		defer sigMu.Unlock()
		return sigLater != nil
	}, 5*time.Second, time.Millisecond)
	sigMu.Lock()
	s := sigLater
	sigMu.Unlock()
	select {
	case <-s:
		t.Fatal("IPFS work at rank 1 must not start foregrounded when item 0 is HTTP")
	default:
	}
	close(gate2)
	m2.DrainForTest()
}
