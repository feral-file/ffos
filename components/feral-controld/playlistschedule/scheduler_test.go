package playlistschedule_test

import (
	"encoding/json"
	"testing"
	"time"

	dp1playlist "github.com/display-protocol/dp1-go/playlist"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest"

	"github.com/feral-file/ffos-user/components/feral-controld/dp1"
	"github.com/feral-file/ffos-user/components/feral-controld/playlistschedule"
	"github.com/feral-file/ffos-user/components/feral-controld/sigverify"
)

func newScheduler(t *testing.T, store playlistschedule.Store) playlistschedule.Scheduler {
	t.Helper()
	return playlistschedule.NewWithStore(func() *time.Location { return time.UTC }, store,
		zaptest.NewLogger(t, zaptest.Level(zap.FatalLevel)))
}

func timed(id, displayAt string) dp1playlist.PlaylistItem {
	it := dp1playlist.PlaylistItem{ID: id, Source: "https://example.com/" + id + ".html"}
	if displayAt != "" {
		it.DisplayAt = &displayAt
	}
	return it
}

// The host owns displayAt, so a scheduled playlist reaches it whole: every
// cohort, future ones included, in document order.
func TestPrepare_ReturnsThePlaylistWholeAndAdvancesAuthority(t *testing.T) {
	sched := newScheduler(t, nil)
	playlist := &dp1.Playlist{Playlist: dp1playlist.Playlist{Items: []dp1playlist.PlaylistItem{
		timed("past", "2026-07-21T00:00:00Z"),
		timed("future", "2099-01-01T00:00:00Z"),
		timed("evergreen", ""),
	}}}
	before := sched.AuthorityToken()

	got := sched.Prepare(playlist)

	assert.Same(t, playlist, got)
	assert.NotEqual(t, before, sched.AuthorityToken())
}

func TestPrepare_RejectsAnUnparseableDisplayAt(t *testing.T) {
	empty := ""
	for name, item := range map[string]dp1playlist.PlaylistItem{
		// §3.5.2 rejects date-only values.
		"date only": timed("bad", "2026-07-21"),
		"empty":     {ID: "bad", Source: "https://example.com/bad.html", DisplayAt: &empty},
	} {
		t.Run(name, func(t *testing.T) {
			sched := newScheduler(t, nil)
			before := sched.AuthorityToken()
			got := sched.Prepare(&dp1.Playlist{Playlist: dp1playlist.Playlist{Items: []dp1playlist.PlaylistItem{item, timed("ok", "")}}})
			assert.Nil(t, got)
			assert.NotEqual(t, before, sched.AuthorityToken(), "a rejected request still supersedes a resolving refresh")
		})
	}
}

func TestInlineDynamicSource_RoundTripPreservesVerdict(t *testing.T) {
	sched := newScheduler(t, nil)

	assert.Nil(t, sched.InlineDynamicSource())
	sched.SetInlineDynamicSource(&dp1.Playlist{
		Playlist:     dp1playlist.Playlist{ID: "d1", Items: []dp1playlist.PlaylistItem{{ID: "i"}}},
		Verification: &sigverify.Verdict{Status: sigverify.StatusValid},
	})

	got := sched.InlineDynamicSource()
	require.NotNil(t, got)
	assert.Equal(t, "d1", got.ID)
	require.NotNil(t, got.Verification)
	assert.Equal(t, sigverify.StatusValid, got.Verification.Status)

	sched.SetInlineDynamicSource(nil)
	assert.Nil(t, sched.InlineDynamicSource())
}

type memStore struct{ source *playlistschedule.Source }

func (m *memStore) Load() (*playlistschedule.Source, error) { return m.source, nil }
func (m *memStore) Save(s playlistschedule.Source) error    { m.source = &s; return nil }
func (m *memStore) Clear() error                            { m.source = nil; return nil }

const inlineSeriesDoc = `{"dpVersion":"1.1.0","id":"11111111-1111-4111-8111-111111111111","title":"t","items":[{"id":"33333333-3333-4333-8333-333333333333","source":"https://example.com/a","duration":10}]}`

// An inline cast's unexpanded document is the one refresh source nothing else
// can rebuild, so it survives a restart; a URL source replaces and clears it.
func TestRefreshSource_InlineDocumentSurvivesARestart(t *testing.T) {
	store := &memStore{}
	id := "11111111-1111-4111-8111-111111111111"
	source := playlistschedule.Source{StaticDocument: []byte(inlineSeriesDoc), ContentContext: "personal"}

	newScheduler(t, store).SetRefreshSource(id, source)
	restored := newScheduler(t, store)

	got := restored.RefreshSource(id)
	assert.Equal(t, []byte(inlineSeriesDoc), got.StaticDocument)
	assert.Equal(t, "personal", got.ContentContext)
	assert.True(t, restored.RefreshSource("other").IsZero(), "a different on-screen playlist never reuses it")

	restored.SetRefreshSource("url-1", playlistschedule.Source{PlaylistURL: "https://example.com/p.json"})
	assert.Nil(t, store.source)
}

// A record from a build that scheduled displayAt itself names a URL or dynamic
// source and no document: nothing to restore.
func TestRefreshSource_RestoreIgnoresAScheduleRecord(t *testing.T) {
	store := &memStore{source: &playlistschedule.Source{PlaylistURL: "https://example.com/p.json"}}

	sched := newScheduler(t, store)

	assert.True(t, sched.RefreshSource("").IsZero())
}

// Player status reports a static-plus-query cast only merged with the query's
// results, so the document itself survives a restart.
func TestRefreshSource_DynamicDocumentWithItsOwnItemsSurvivesARestart(t *testing.T) {
	const mixed = `{"dpVersion":"1.0.0","id":"11111111-1111-4111-8111-111111111111","title":"t",
	  "items":[{"id":"33333333-3333-4333-8333-333333333333","source":"https://example.com/a","futureField":1}],
	  "dynamicQuery":{"profile":"graphql-v1","endpoint":"https://example.com/graphql","query":"query { items { source } }",
	    "responseMapping":{"itemsPath":"data.items","itemSchema":"dp1/1.0"}}}`
	var playlist dp1.Playlist
	require.NoError(t, json.Unmarshal([]byte(mixed), &playlist))
	// The store round-trips through JSON, as the file store does.
	encoded, err := json.Marshal(playlistschedule.Source{DynamicPlaylist: &playlist})
	require.NoError(t, err)
	var stored playlistschedule.Source
	require.NoError(t, json.Unmarshal(encoded, &stored))

	restored := newScheduler(t, &memStore{source: &stored})

	got := restored.RefreshSource(playlist.ID).DynamicPlaylist
	require.NotNil(t, got)
	assert.True(t, got.HasStaticBesideQuery())
	kept, err := json.Marshal(got)
	require.NoError(t, err)
	assert.Contains(t, string(kept), "futureField")
}
