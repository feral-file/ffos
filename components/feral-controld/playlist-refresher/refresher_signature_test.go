package refresher_test

// The refresher's share of DP-1 signature verification
// (feral-file/ffos-user#307): it re-publishes the verdict of what it
// re-pushes, and publishes nothing for the cached-copy fallback, which
// carries no verdict.

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest"

	dp1playlist "github.com/display-protocol/dp1-go/playlist"

	"github.com/feral-file/ffos-user/components/feral-controld/commands"
	"github.com/feral-file/ffos-user/components/feral-controld/dp1"
	"github.com/feral-file/ffos-user/components/feral-controld/mocks"
	"github.com/feral-file/ffos-user/components/feral-controld/offlinecache"
	refresher "github.com/feral-file/ffos-user/components/feral-controld/playlist-refresher"
	"github.com/feral-file/ffos-user/components/feral-controld/playlistschedule"
	"github.com/feral-file/ffos-user/components/feral-controld/sigverify"
	"github.com/feral-file/ffos-user/components/feral-controld/wrapper"
)

// castAt is the host cast playerOKResponse names.
var castAt = sigverify.Fence{Instance: "host-test", Generation: 7}

func signedFixture(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "sigverify", "testdata", "feed-dd875fbe.json"))
	require.NoError(t, err)
	return raw
}

// TestRefresher_SoftRefresh_BindsTheNewVerdictAtTheReplyGeneration: the host
// applies a soft refresh (refresh:true, playback.update) under the cast's own
// id and URL and moves what it shows onto the new generation. A changed
// verdict is withdrawn before the send, then bound to the cast's identity at
// the reply's generation; the outgoing occurrence (earlier generation) is not
// attested.
func TestRefresher_SoftRefresh_BindsTheNewVerdictAtTheReplyGeneration(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()
	setupBackgroundMocks(ts)
	active := &sigverify.Active{}
	refresher.SetSignatureVerification(ts.refresher, active, zaptest.NewLogger(t))

	playlistURL := "http://example.com/playlist.json"
	active.Set("", playlistURL, sigverify.StatusUnsigned, castAt)
	verdict := sigverify.Verify(signedFixture(t))
	require.Equal(t, sigverify.StatusValid, verdict.Status)
	playlist := createMockPlaylistNoDynamic()
	playlist.ID = ""
	playlist.Verification = &verdict

	sent := make(chan struct{}, 1)
	ts.mockStatusPoller.EXPECT().
		FetchPlayerStatus(ts.ctx).
		Return(createMockPlayerStatus(string(commands.CMD_DISPLAY_PLAYLIST), &playlistURL, nil), nil).
		AnyTimes()
	ts.mockDP1.EXPECT().FetchPlaylist(ts.ctx, playlistURL).Return(playlist, json.RawMessage(nil), nil).AnyTimes()
	ts.mockPlayer.EXPECT().Send(gomock.Any()).DoAndReturn(func(payload string) (any, error) {
		assert.Contains(t, payload, `"refresh":true`, "this pass must be a soft refresh")
		if _, stillAttested := active.Lookup(castAt, "", playlistURL); stillAttested {
			t.Error("the slot must be reconciled BEFORE the send goes out")
		}
		select {
		case sent <- struct{}{}:
		default:
		}
		return map[string]interface{}{"message": map[string]interface{}{
			"ok": true, "runtime": map[string]interface{}{"instance": castAt.Instance, "generation": castAt.Generation + 1},
		}}, nil
	}).AnyTimes()

	ts.refresher.Start()
	select {
	case <-sent:
	case <-time.After(2 * time.Second):
		t.Fatal("refresher never re-pushed")
	}
	time.Sleep(200 * time.Millisecond)
	ts.refresher.Stop()

	_, found := active.Lookup(castAt, "", playlistURL)
	assert.False(t, found, "the occurrence from before the refresh is not attested")
	refreshed := sigverify.Fence{Instance: castAt.Instance, Generation: castAt.Generation + 1}
	st, found := active.Lookup(refreshed, "", playlistURL)
	assert.True(t, found, "the refreshed items are attested under the cast's URL")
	assert.Equal(t, sigverify.StatusValid, st)
}

// TestRefresher_SoftRefresh_SameVerdictKeepsAnnotation: when the refreshed
// document carries the same verdict the slot already holds, the annotation
// is kept — it is true of either document.
func TestRefresher_SoftRefresh_SameVerdictKeepsAnnotation(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()
	setupBackgroundMocks(ts)
	active := &sigverify.Active{}
	refresher.SetSignatureVerification(ts.refresher, active, zaptest.NewLogger(t))

	playlistURL := "http://example.com/playlist.json"
	active.Set("pl-refreshed", playlistURL, sigverify.StatusValid, castAt)
	verdict := sigverify.Verify(signedFixture(t))
	require.Equal(t, sigverify.StatusValid, verdict.Status)
	playlist := createMockPlaylistNoDynamic()
	playlist.ID = "pl-refreshed"
	playlist.Verification = &verdict

	ts.mockStatusPoller.EXPECT().
		FetchPlayerStatus(ts.ctx).
		Return(createMockPlayerStatus(string(commands.CMD_DISPLAY_PLAYLIST), &playlistURL, nil), nil).
		AnyTimes()
	ts.mockDP1.EXPECT().FetchPlaylist(ts.ctx, playlistURL).Return(playlist, json.RawMessage(nil), nil).AnyTimes()
	ts.mockPlayer.EXPECT().Send(gomock.Any()).Return(playerOKResponse(), nil).AnyTimes()

	ts.refresher.Start()
	require.Eventually(t, func() bool {
		_, ok := active.Lookup(castAt, "pl-refreshed", playlistURL)
		return ok
	}, 2*time.Second, 10*time.Millisecond)
	ts.refresher.Stop()

	st, _ := active.Lookup(castAt, "", playlistURL)
	assert.Equal(t, sigverify.StatusValid, st)
}

type captureRefresh chan commands.Command

func (captureRefresh) Ready(context.Context) bool { return true }
func (c captureRefresh) Send(_ context.Context, cmd commands.Command) (any, error) {
	select {
	case c <- cmd:
	default:
	}
	return playerOKResponse(), nil
}

// Even a verifiable cached download must not republish a live URL verdict.
func TestRefresher_CachedFallback_ClearsSlot(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()
	setupBackgroundMocks(ts)
	logger := zaptest.NewLogger(t, zaptest.Level(zap.FatalLevel))

	mockOfflineCache := mocks.NewMockOfflineCacheService(ts.ctrl)
	sent := make(captureRefresh, 1)
	r := refresher.New(ts.ctx, ts.mockDP1, ts.mockStatusPoller, sent, nil, mockOfflineCache, wrapper.NewJSON(), nil, ts.mockClock, logger)
	active := &sigverify.Active{}
	refresher.SetSignatureVerification(r, active, logger)

	playlistURL := "http://example.com/playlist.json"
	active.Set("live-1", playlistURL, sigverify.StatusValid, castAt) // an earlier live pass of this URL
	cachedRaw := signedFixture(t)
	ts.mockStatusPoller.EXPECT().
		FetchPlayerStatus(ts.ctx).
		Return(createMockPlayerStatus(string(commands.CMD_DISPLAY_PLAYLIST), &playlistURL, nil), nil).
		AnyTimes()
	ts.mockDP1.EXPECT().FetchPlaylist(ts.ctx, playlistURL).Return(nil, json.RawMessage(nil), errors.New("offline")).AnyTimes()
	mockOfflineCache.EXPECT().CachedPlaylistForURL(playlistURL).Return(json.RawMessage(cachedRaw), nil).AnyTimes()
	r.Start()
	defer r.Stop()
	select {
	case cmd := <-sent:
		require.Equal(t, true, cmd.Arguments["refresh"])
		require.Equal(t, &commands.OriginalDocument{ID: cmd.Arguments["dp1_call"].(*dp1.Playlist).ID, SHA256: fmt.Sprintf("%x", sha256.Sum256(cachedRaw)), Verification: "valid"}, cmd.Original)
	case <-time.After(2 * time.Second):
		t.Fatal("refresher never re-pushed the cached copy")
	}

	_, found := active.Lookup(castAt, "live-1", playlistURL)
	assert.False(t, found, "the earlier verdict must not survive a cached re-push of the same URL")
}

// scheduledRefresher builds a refresher over a REAL scheduler, for schedules
// whose active cohort is non-empty and therefore pushed. The scheduler's timer
// is parked on ctx so no cutover fires on its own.
func scheduledRefresher(t *testing.T, ts *testSetup, offlineCache *mocks.MockOfflineCacheService) (refresher.Refresher, *sigverify.Active) {
	t.Helper()
	logger := zaptest.NewLogger(t, zaptest.Level(zap.FatalLevel))
	setupBackgroundMocks(ts)
	ts.mockClock.EXPECT().Now().Return(time.Date(2026, 7, 22, 12, 0, 0, 0, time.UTC)).AnyTimes()
	ts.mockClock.EXPECT().SleepContext(gomock.Any(), gomock.Any()).DoAndReturn(
		func(c context.Context, _ time.Duration) error { <-c.Done(); return c.Err() },
	).AnyTimes()
	sched := playlistschedule.New(ts.ctx, mocks.CommandSender{Player: ts.mockPlayer}, ts.mockClock, func() *time.Location { return time.UTC }, logger)
	t.Cleanup(sched.Stop)
	var cache offlinecache.Service
	if offlineCache != nil {
		cache = offlineCache
	}
	r := refresher.New(ts.ctx, ts.mockDP1, ts.mockStatusPoller, mocks.CommandSender{Player: ts.mockPlayer}, nil, cache, wrapper.NewJSON(), sched, ts.mockClock, logger)
	active := &sigverify.Active{}
	refresher.SetSignatureVerification(r, active, logger)
	return r, active
}

// TestRefresher_ForceCast_UnpublishedAcrossGenerationBump: the cold-cache
// reconstruction of a scheduled playlist is a force-display; when the page
// generation moves while the send is in flight, its accepted reply is for a
// page that is gone, so the verdict is not published.
func TestRefresher_ForceCast_UnpublishedAcrossGenerationBump(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()
	r, active := scheduledRefresher(t, ts, nil)
	gen := uint64(1)
	refresher.SetSessionGeneration(r, func() uint64 { return gen }, zap.NewNop())

	playlistURL := "http://example.com/daily.json"
	today, tomorrow := "2026-07-22T00:00:00Z", "2026-07-23T00:00:00Z"
	v2 := &dp1.Playlist{Playlist: dp1playlist.Playlist{
		ID: "v2",
		Items: []dp1playlist.PlaylistItem{
			{ID: "today", Source: "https://example.com/today", DisplayAt: &today},
			{ID: "tomorrow", Source: "https://example.com/tomorrow", DisplayAt: &tomorrow},
		},
	}}
	unsigned := sigverify.Verify([]byte(`{"dpVersion":"1.1.0","title":"v2","items":[]}`))
	v2.Verification = &unsigned

	sent := make(chan struct{}, 1)
	ts.mockStatusPoller.EXPECT().
		FetchPlayerStatus(ts.ctx).
		Return(createMockPlayerStatus(string(commands.CMD_DISPLAY_PLAYLIST), &playlistURL, nil), nil).
		AnyTimes()
	ts.mockDP1.EXPECT().FetchPlaylist(ts.ctx, playlistURL).Return(v2, json.RawMessage(nil), nil).AnyTimes()
	ts.mockPlayer.EXPECT().Send(gomock.Any()).DoAndReturn(func(payload string) (any, error) {
		assert.Contains(t, payload, `"now_display"`, "cold-cache reconstruction is a force display")
		gen++ // the page reloads while the send is in flight
		select {
		case sent <- struct{}{}:
		default:
		}
		return playerOKResponse(), nil
	}).AnyTimes()

	r.Start()
	select {
	case <-sent:
	case <-time.After(2 * time.Second):
		t.Fatal("refresher never force-displayed")
	}
	time.Sleep(200 * time.Millisecond)
	r.Stop()

	_, ok := active.Lookup(castAt, "v2", playlistURL)
	assert.False(t, ok, "an accepted reply from a page that is gone publishes nothing")
}

// TestRefresher_ForceCast_PublishesAtTheReplysHostCast: a force re-push that
// reached the screen publishes its verdict bound to the host cast the accepted
// reply named, so the outgoing work (an earlier generation) is not attested.
func TestRefresher_ForceCast_PublishesAtTheReplysHostCast(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()
	r, active := scheduledRefresher(t, ts, nil)
	gen := uint64(1)
	refresher.SetSessionGeneration(r, func() uint64 { return gen }, zap.NewNop())

	playlistURL := "http://example.com/daily.json"
	today, tomorrow := "2026-07-22T00:00:00Z", "2026-07-23T00:00:00Z"
	v2 := &dp1.Playlist{Playlist: dp1playlist.Playlist{
		ID: "v2",
		Items: []dp1playlist.PlaylistItem{
			{ID: "today", Source: "https://example.com/today", DisplayAt: &today},
			{ID: "tomorrow", Source: "https://example.com/tomorrow", DisplayAt: &tomorrow},
		},
	}}
	unsigned := sigverify.Verify([]byte(`{"dpVersion":"1.1.0","title":"v2","items":[]}`))
	v2.Verification = &unsigned

	sent := make(chan struct{}, 1)
	ts.mockStatusPoller.EXPECT().
		FetchPlayerStatus(ts.ctx).
		Return(createMockPlayerStatus(string(commands.CMD_DISPLAY_PLAYLIST), &playlistURL, nil), nil).
		AnyTimes()
	ts.mockDP1.EXPECT().FetchPlaylist(ts.ctx, playlistURL).Return(v2, json.RawMessage(nil), nil).AnyTimes()
	ts.mockPlayer.EXPECT().Send(gomock.Any()).DoAndReturn(func(payload string) (any, error) {
		assert.Contains(t, payload, `"now_display"`, "cold-cache reconstruction is a force display")
		select {
		case sent <- struct{}{}:
		default:
		}
		return playerOKResponse(), nil
	}).AnyTimes()

	r.Start()
	select {
	case <-sent:
	case <-time.After(2 * time.Second):
		t.Fatal("refresher never force-displayed")
	}
	time.Sleep(200 * time.Millisecond)
	r.Stop()

	st, ok := active.Lookup(castAt, "v2", playlistURL)
	assert.True(t, ok)
	assert.Equal(t, sigverify.StatusUnsigned, st)
	_, ok = active.Lookup(sigverify.Fence{Instance: castAt.Instance, Generation: castAt.Generation - 1}, "v2", playlistURL)
	assert.False(t, ok, "the outgoing work belongs to the previous cast")
}

// TestRefresher_SetSignatureVerification_ForeignImplementationIsLeftAlone
// pins the setter's contract: a non-concrete Refresher logs and is untouched
// rather than panicking.
func TestRefresher_SetSignatureVerification_ForeignImplementationIsLeftAlone(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()
	foreign := mocks.NewMockRefresher(ctrl)

	assert.NotPanics(t, func() {
		refresher.SetSignatureVerification(foreign, &sigverify.Active{}, zap.NewNop())
	})
}

// A dynamic refresh must retain the original document verdict, even though
// player status omits it, so diagnostics continue to describe the signed source.
func TestRefresher_InlineDynamicUsesRetainedVerifiedSource(t *testing.T) {
	logger := zaptest.NewLogger(t, zaptest.Level(zap.FatalLevel))
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	mockPlayer := mocks.NewMockPlayer(ctrl)
	mockStatusPoller := mocks.NewMockStatusPoller(ctrl)
	mockDP1 := mocks.NewMockDP1(ctrl)
	stubPassthroughCastPlan(mockDP1)
	mockClock := mocks.NewMockClock(ctrl)
	mockPlayer.EXPECT().Ready().Return(true).AnyTimes()
	mockTicker := mocks.NewMockTicker(ctrl)
	mockTicker.EXPECT().C().Return(make(chan time.Time, 1)).AnyTimes()
	mockTicker.EXPECT().Stop().AnyTimes()
	mockClock.EXPECT().NewTicker(gomock.Any()).Return(mockTicker).AnyTimes()
	mockClock.EXPECT().SleepContext(gomock.Any(), gomock.Any()).Return(nil).AnyTimes()

	sched := &fakePlaylistScheduler{}
	r := refresher.New(ctx, mockDP1, mockStatusPoller, mocks.CommandSender{Player: mockPlayer}, nil, nil, wrapper.NewJSON(), sched, mockClock, logger)
	active := &sigverify.Active{}
	refresher.SetSignatureVerification(r, active, logger)

	// Player status carries the dynamic inline playlist with NO verdict.
	onScreen := createMockPlaylist()
	onScreen.ID = "dyn-1"
	onScreen.Verification = nil
	require.True(t, onScreen.HasDynamicContent())
	// The display request retained the verified document (same id, valid verdict).
	retained := createMockPlaylist()
	retained.ID = "dyn-1"
	valid := sigverify.Verdict{Status: sigverify.StatusValid}
	retained.Verification = &valid
	sched.SetInlineDynamicSource(retained)

	mockStatusPoller.EXPECT().FetchPlayerStatus(ctx).
		Return(createMockPlayerStatus(string(commands.CMD_DISPLAY_PLAYLIST), nil, onScreen), nil).AnyTimes()

	// The refresher must hand ProcessDynamicPlaylist the RETAINED document
	// (verdict intact), not the verdict-less player-status copy; the value
	// copy carries the verdict through hydration.
	mockDP1.EXPECT().HydrateDynamicPlaylist(ctx, gomock.Any()).
		DoAndReturn(func(_ context.Context, in dp1.Playlist) (*dp1.Playlist, error) {
			require.NotNil(t, in.Verification, "refresher must re-resolve the retained verified source")
			assert.Equal(t, sigverify.StatusValid, in.Verification.Status)
			out := in
			return &out, nil
		}).AnyTimes()

	// The refreshed document reaches the player.
	pushed := make(chan struct{}, 1)
	mockPlayer.EXPECT().Send(gomock.Any()).
		DoAndReturn(func(string) (interface{}, error) {
			select {
			case pushed <- struct{}{}:
			default:
			}
			return playerOKResponse(), nil
		}).AnyTimes()

	r.Start()
	select {
	case <-pushed:
	case <-time.After(2 * time.Second):
		t.Fatal("refresh of a valid inline dynamic playlist must push")
	}
	r.Stop()
}

func TestRestoredStaticRefreshRechecksOriginalForNativePlan(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()
	setupBackgroundMocks(ts)
	raw := signedFixture(t)
	scheduler := &fakePlaylistScheduler{source: playlistschedule.Source{StaticDocument: raw, ContentContext: "curated"}}
	ts.mockStatusPoller.EXPECT().FetchPlayerStatus(ts.ctx).Return(nil, nil).AnyTimes()
	sent := make(captureRefresh, 1)
	r := refresher.New(ts.ctx, ts.mockDP1, ts.mockStatusPoller, sent, nil, nil, wrapper.NewJSON(), scheduler, ts.mockClock, zap.NewNop())
	refresher.SetSignatureVerification(r, &sigverify.Active{}, zap.NewNop())
	r.Start()
	defer r.Stop()
	select {
	case cmd := <-sent:
		require.NotNil(t, cmd.Original)
		require.Equal(t, "valid", cmd.Original.Verification)
		require.Equal(t, fmt.Sprintf("%x", sha256.Sum256(raw)), cmd.Original.SHA256)
		require.Nil(t, cmd.Arguments["dp1_call"].(*dp1.Playlist).Verification)
	case <-time.After(2 * time.Second):
		t.Fatal("no refresh of the restored source")
	}
}
