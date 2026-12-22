package offlinecache

import (
	"context"
	"testing"
	"time"

	dp1playlist "github.com/display-protocol/dp1-go/playlist"
	"github.com/stretchr/testify/assert"
	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/ipfs"
	"github.com/feral-file/ffos-user/components/feral-controld/wrapper"
)

// Only a failure no later read can change is final. A full store is one while
// the playlist's own works fill it; an eviction that stopped at its bound is
// not, since the next read evicts further.
func TestIPFSFailureThatIsFinal(t *testing.T) {
	source := "https://bafybeidswufvlpcqy4yzsr5wbbvbippr4afxc2dyoo6th2istbmuuqyeye.ipfs.invalid/"
	for name, tc := range map[string]struct {
		err   error
		final bool
	}{
		"the playlist fills the store": {errPlaylistFillsStore, true},
		"over the limits":              {ipfs.ErrTooLarge, true},
		"more to evict":                {errCacheDiskPressure, false},
		"nobody answered":              {ipfs.ErrStalled, false},
	} {
		t.Run(name, func(t *testing.T) {
			key := SourceKey(source)
			m := &DeviceLocalMaterializer{logger: zap.NewNop(), now: time.Now, failures: map[string]*ipfsFailure{}, protected: map[string]bool{key: true}}
			m.retryLater(dp1playlist.PlaylistItem{Source: source}, &deviceLocalJob{err: tc.err})
			f := m.failures[key]
			if assert.NotNil(t, f) {
				assert.Equal(t, tc.final, f.retry == nil)
				f.stop()
			}
		})
	}
}

// A work the playlist left no room for is read again when the playlist
// changes, and not before.
func TestIPFSNoRoomIsForgottenWithThePlaylist(t *testing.T) {
	const origin = "https://bafybeidswufvlpcqy4yzsr5wbbvbippr4afxc2dyoo6th2istbmuuqyeye.ipfs.invalid/?"
	a, c := dp1playlist.PlaylistItem{Source: origin + "a"}, dp1playlist.PlaylistItem{Source: origin + "c"}
	store := NewStore(t.TempDir(), wrapper.NewOS(), wrapper.NewJSON(), zap.NewNop())
	ctx, cancel := context.WithCancel(context.Background())
	m := NewDeviceLocalMaterializer(DeviceLocalMaterializerConfig{Store: store, Logger: zap.NewNop(), Base: ctx})
	defer m.DrainForTest()
	defer cancel()
	m.protected = map[string]bool{SourceKey(a.Source): true, SourceKey(c.Source): true}
	m.retryLater(c, &deviceLocalJob{err: errPlaylistFillsStore})
	m.failures[SourceKey(a.Source)] = &ipfsFailure{} // so nothing but c could be read
	m.Ensure(ctx, []dp1playlist.PlaylistItem{a, c}, 0)
	assert.True(t, m.failed(c.Source))
	m.Ensure(ctx, []dp1playlist.PlaylistItem{c}, 0)
	m.mu.Lock()
	f := m.failures[SourceKey(c.Source)]
	m.mu.Unlock()
	assert.True(t, f == nil || !f.noRoom)
}
