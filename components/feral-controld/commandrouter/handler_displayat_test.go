package commandrouter_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	dp1playlist "github.com/display-protocol/dp1-go/playlist"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest"

	"github.com/feral-file/ffos-user/components/feral-controld/commandrouter"
	"github.com/feral-file/ffos-user/components/feral-controld/commands"
	"github.com/feral-file/ffos-user/components/feral-controld/dp1"
	"github.com/feral-file/ffos-user/components/feral-controld/mocks"
	"github.com/feral-file/ffos-user/components/feral-controld/playlistschedule"
)

// The native host owns displayAt: the player receives every cohort, past,
// current and future, and selects them on its own clock.
func TestCommandHandler_Process_DisplayPlaylist_SendsTheWholeSchedule(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	logger := zaptest.NewLogger(t, zaptest.Level(zap.FatalLevel))
	ctx := context.Background()
	mockExecutor := newRoutableExecutor(ctrl)
	mockPlayer := mocks.NewMockPlayer(ctrl)
	mockDP1 := mocks.NewMockDP1(ctrl)
	mockStatusPoller := mocks.NewMockStatusPoller(ctrl)
	mockJSON := mocks.NewMockJSON(ctrl)
	mockClock := mocks.NewMockClock(ctrl)

	loc := time.UTC
	now := time.Date(2026, 7, 22, 12, 0, 0, 0, loc)
	mockClock.EXPECT().Now().Return(now).AnyTimes()
	mockClock.EXPECT().SleepContext(gomock.Any(), gomock.Any()).DoAndReturn(
		func(c context.Context, _ time.Duration) error {
			<-c.Done()
			return c.Err()
		},
	).AnyTimes()

	sched := playlistschedule.New(func() *time.Location {
		return loc
	}, logger)
	handler := commandrouter.New(mockExecutor, mocks.CommandSender{Player: mockPlayer}, mockDP1, mockStatusPoller, nil, nil, nil, sched, mockJSON, logger)

	playlistURL := "https://example.com/daily.json"
	full := &dp1.Playlist{
		Playlist: dp1playlist.Playlist{
			Title: "Daily",
			Items: []dp1playlist.PlaylistItem{
				{ID: "day21", Title: "Day 21", Source: "https://example.com/21.html", DisplayAt: strPtr("2026-07-21T00:00:00Z")},
				{ID: "day22", Title: "Day 22", Source: "https://example.com/22.html", DisplayAt: strPtr("2026-07-22T00:00:00Z")},
				{ID: "day23", Title: "Day 23", Source: "https://example.com/23.html", DisplayAt: strPtr("2026-07-23T00:00:00Z")},
			},
		},
	}

	mockDP1.EXPECT().ProcessPlaylistURLForCast(ctx, playlistURL, gomock.Any()).Return(full, dp1.CastPlan{}, nil)
	mockPlayer.EXPECT().Send(gomock.Any()).DoAndReturn(
		func(payload string) (interface{}, error) {
			var cmd commands.Command
			require.NoError(t, json.Unmarshal([]byte(payload), &cmd))
			pl, ok := cmd.Arguments["dp1_call"].(map[string]interface{})
			require.True(t, ok, "dp1_call should be present")
			items, ok := pl["items"].([]interface{})
			require.True(t, ok)
			require.Len(t, items, 3)
			for i, id := range []string{"day21", "day22", "day23"} {
				assert.Equal(t, id, items[i].(map[string]interface{})["id"])
			}
			// Display path must force-display: player rejects missing intent.action.
			intent, ok := cmd.Arguments["intent"].(map[string]interface{})
			require.True(t, ok, "intent should be present")
			assert.Equal(t, "now_display", intent["action"])
			assert.NotContains(t, payload, `"refresh":true`)
			return playerOkResponse(), nil
		},
	)
	mockStatusPoller.EXPECT().ForceRefresh().Times(1)

	_, err := handler.Process(ctx, commands.Command{
		Type:      commands.CMD_DISPLAY_PLAYLIST,
		Arguments: map[string]interface{}{"playlistUrl": playlistURL},
	})
	require.NoError(t, err)
}

// An unparseable displayAt fails the display request before anything reaches
// the player.
func TestCommandHandler_Process_DisplayPlaylist_RejectsAnInvalidDisplayAt(t *testing.T) {
	ts := setup(t)
	defer ts.teardown()
	handler := commandrouter.New(ts.mockExecutor, mocks.CommandSender{Player: ts.mockPlayer}, ts.mockDP1, ts.mockStatusPoller, nil, nil, nil,
		playlistschedule.New(func() *time.Location { return time.UTC }, zap.NewNop()), ts.mockJSON, zap.NewNop())
	playlistURL := "https://example.com/bad.json"
	ts.mockDP1.EXPECT().ProcessPlaylistURLForCast(gomock.Any(), playlistURL, gomock.Any()).Return(&dp1.Playlist{Playlist: dp1playlist.Playlist{
		Items: []dp1playlist.PlaylistItem{{ID: "bad", Source: "https://example.com/bad.html", DisplayAt: strPtr("2026-07-21")}},
	}}, dp1.CastPlan{}, nil)
	ts.mockPlayer.EXPECT().Send(gomock.Any()).Times(0)

	_, err := handler.Process(ts.ctx, commands.Command{
		Type:      commands.CMD_DISPLAY_PLAYLIST,
		Arguments: map[string]interface{}{"playlistUrl": playlistURL},
	})

	require.ErrorContains(t, err, "invalid displayAt")
}

func TestCommandHandler_Process_DisplayPlaylist_PreservesExplicitIntent(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	logger := zaptest.NewLogger(t, zaptest.Level(zap.FatalLevel))
	ctx := context.Background()
	mockExecutor := newRoutableExecutor(ctrl)
	mockPlayer := mocks.NewMockPlayer(ctrl)
	mockDP1 := mocks.NewMockDP1(ctrl)
	mockStatusPoller := mocks.NewMockStatusPoller(ctrl)
	mockJSON := mocks.NewMockJSON(ctrl)
	mockClock := mocks.NewMockClock(ctrl)

	now := time.Date(2026, 7, 22, 12, 0, 0, 0, time.UTC)
	mockClock.EXPECT().Now().Return(now).AnyTimes()
	mockClock.EXPECT().SleepContext(gomock.Any(), gomock.Any()).DoAndReturn(
		func(c context.Context, _ time.Duration) error {
			<-c.Done()
			return c.Err()
		},
	).AnyTimes()

	sched := playlistschedule.New(func() *time.Location {
		return time.UTC
	}, logger)
	handler := commandrouter.New(mockExecutor, mocks.CommandSender{Player: mockPlayer}, mockDP1, mockStatusPoller, nil, nil, nil, sched, mockJSON, logger)

	playlistURL := "https://example.com/plain.json"
	full := &dp1.Playlist{
		Playlist: dp1playlist.Playlist{
			Title: "Plain",
			Items: []dp1playlist.PlaylistItem{
				{ID: "a", Title: "A", Source: "https://example.com/a.html"},
			},
		},
	}
	mockDP1.EXPECT().ProcessPlaylistURLForCast(ctx, playlistURL, gomock.Any()).Return(full, dp1.CastPlan{}, nil)
	mockPlayer.EXPECT().Send(gomock.Any()).DoAndReturn(
		func(payload string) (interface{}, error) {
			var cmd commands.Command
			require.NoError(t, json.Unmarshal([]byte(payload), &cmd))
			intent, ok := cmd.Arguments["intent"].(map[string]interface{})
			require.True(t, ok)
			assert.Equal(t, "custom_action", intent["action"])
			return playerOkResponse(), nil
		},
	)
	mockStatusPoller.EXPECT().ForceRefresh().Times(1)

	_, err := handler.Process(ctx, commands.Command{
		Type: commands.CMD_DISPLAY_PLAYLIST,
		Arguments: map[string]interface{}{
			"playlistUrl": playlistURL,
			"intent": map[string]interface{}{
				"action": "custom_action",
			},
		},
	})
	require.NoError(t, err)
}

func TestCommandHandler_Process_DisplayPlaylist_DefaultsIntentOnPlainPlaylist(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	logger := zaptest.NewLogger(t, zaptest.Level(zap.FatalLevel))
	ctx := context.Background()
	mockExecutor := newRoutableExecutor(ctrl)
	mockPlayer := mocks.NewMockPlayer(ctrl)
	mockDP1 := mocks.NewMockDP1(ctrl)
	mockStatusPoller := mocks.NewMockStatusPoller(ctrl)
	mockJSON := mocks.NewMockJSON(ctrl)
	mockClock := mocks.NewMockClock(ctrl)

	now := time.Date(2026, 7, 22, 12, 0, 0, 0, time.UTC)
	mockClock.EXPECT().Now().Return(now).AnyTimes()
	mockClock.EXPECT().SleepContext(gomock.Any(), gomock.Any()).DoAndReturn(
		func(c context.Context, _ time.Duration) error {
			<-c.Done()
			return c.Err()
		},
	).AnyTimes()

	sched := playlistschedule.New(func() *time.Location {
		return time.UTC
	}, logger)
	handler := commandrouter.New(mockExecutor, mocks.CommandSender{Player: mockPlayer}, mockDP1, mockStatusPoller, nil, nil, nil, sched, mockJSON, logger)

	playlistURL := "https://example.com/plain.json"
	full := &dp1.Playlist{
		Playlist: dp1playlist.Playlist{
			Title: "Plain",
			Items: []dp1playlist.PlaylistItem{
				{ID: "a", Title: "A", Source: "https://example.com/a.html"},
			},
		},
	}
	mockDP1.EXPECT().ProcessPlaylistURLForCast(ctx, playlistURL, gomock.Any()).Return(full, dp1.CastPlan{}, nil)
	mockPlayer.EXPECT().Send(gomock.Any()).DoAndReturn(
		func(payload string) (interface{}, error) {
			var cmd commands.Command
			require.NoError(t, json.Unmarshal([]byte(payload), &cmd))
			intent, ok := cmd.Arguments["intent"].(map[string]interface{})
			require.True(t, ok, "a plain display request must still default intent.action")
			assert.Equal(t, "now_display", intent["action"])
			return playerOkResponse(), nil
		},
	)
	mockStatusPoller.EXPECT().ForceRefresh().Times(1)

	_, err := handler.Process(ctx, commands.Command{
		Type:      commands.CMD_DISPLAY_PLAYLIST,
		Arguments: map[string]interface{}{"playlistUrl": playlistURL},
	})
	require.NoError(t, err)
}

// trackingScheduler counts player-push sections around the real scheduler.
type trackingScheduler struct {
	playlistschedule.Scheduler
	pushCalls int
}

func (t *trackingScheduler) WithPlayerPush(fn func()) {
	t.pushCalls++
	t.Scheduler.WithPlayerPush(fn)
}

func TestCommandHandler_Process_DisplayPlaylist_UsesWithPlayerPush(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	logger := zaptest.NewLogger(t, zaptest.Level(zap.FatalLevel))
	ctx := context.Background()
	mockExecutor := newRoutableExecutor(ctrl)
	mockPlayer := mocks.NewMockPlayer(ctrl)
	mockDP1 := mocks.NewMockDP1(ctrl)
	mockStatusPoller := mocks.NewMockStatusPoller(ctrl)
	mockJSON := mocks.NewMockJSON(ctrl)
	mockClock := mocks.NewMockClock(ctrl)

	now := time.Date(2026, 7, 22, 12, 0, 0, 0, time.UTC)
	mockClock.EXPECT().Now().Return(now).AnyTimes()
	mockClock.EXPECT().SleepContext(gomock.Any(), gomock.Any()).DoAndReturn(
		func(c context.Context, _ time.Duration) error {
			<-c.Done()
			return c.Err()
		},
	).AnyTimes()

	inner := playlistschedule.New(func() *time.Location {
		return time.UTC
	}, logger)
	track := &trackingScheduler{Scheduler: inner}
	handler := commandrouter.New(mockExecutor, mocks.CommandSender{Player: mockPlayer}, mockDP1, mockStatusPoller, nil, nil, nil, track, mockJSON, logger)

	playlistURL := "https://example.com/daily.json"
	full := &dp1.Playlist{
		Playlist: dp1playlist.Playlist{
			Title: "Daily",
			Items: []dp1playlist.PlaylistItem{
				{ID: "day22", Title: "Day 22", Source: "https://example.com/22.html", DisplayAt: strPtr("2026-07-22T00:00:00Z")},
			},
		},
	}
	mockDP1.EXPECT().ProcessPlaylistURLForCast(ctx, playlistURL, gomock.Any()).Return(full, dp1.CastPlan{}, nil)
	mockPlayer.EXPECT().Send(gomock.Any()).Return(playerOkResponse(), nil)
	mockStatusPoller.EXPECT().ForceRefresh().Times(1)

	_, err := handler.Process(ctx, commands.Command{
		Type:      commands.CMD_DISPLAY_PLAYLIST,
		Arguments: map[string]interface{}{"playlistUrl": playlistURL},
	})
	require.NoError(t, err)
	assert.Equal(t, 1, track.pushCalls, "displayPlaylist must serialize player sends via WithPlayerPush")
}

func strPtr(s string) *string { return &s }
