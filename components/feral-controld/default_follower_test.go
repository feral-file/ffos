package main

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/commands"
	"github.com/feral-file/ffos-user/components/feral-controld/playercontrol"
	"github.com/feral-file/ffos-user/components/feral-controld/playerlink"
)

const (
	oldDefault = "https://feed.example/api/v1/playlists/old"
	newDefault = "https://feed.example/api/v1/playlists/new"
)

type followPlayer struct {
	playercontrol.Player
	state playerlink.Snapshot
	err   error
}

func (p *followPlayer) Snapshot(context.Context) (playerlink.Snapshot, error) { return p.state, p.err }

type followRouter struct {
	commands []commands.Command
	ctx      context.Context
	refuse   error
	notOK    bool
}

func (r *followRouter) Process(ctx context.Context, c commands.Command) (any, error) {
	r.ctx = ctx
	r.commands = append(r.commands, c)
	if r.refuse != nil {
		return nil, r.refuse
	}
	return map[string]any{"message": map[string]any{"ok": !r.notOK}}, nil
}

func playing(url string) playerlink.Snapshot {
	return playerlink.Snapshot{PlaylistURL: url, PlaylistRef: &playerlink.PlaylistRef{ItemCount: 1}}
}

func newFollower(t *testing.T, player *followPlayer, router *followRouter, pointer string) *defaultFollower {
	t.Helper()
	record := &defaultRecord{path: filepath.Join(t.TempDir(), "state", "default-playlist")}
	require.NoError(t, record.save(oldDefault))
	return &defaultFollower{
		player:  player,
		router:  router,
		pointer: func(context.Context) (string, error) { return pointer, nil },
		record:  record,
		logger:  zap.NewNop(),
	}
}

func recorded(t *testing.T, f *defaultFollower) string {
	t.Helper()
	// A second record over the same file is what a restarted daemon reads.
	url, _, err := (&defaultRecord{path: f.record.path}).load()
	require.NoError(t, err)
	return url
}

func TestFollowSwitchesADeviceOnTheOldDefault(t *testing.T) {
	router := &followRouter{}
	f := newFollower(t, &followPlayer{state: playing(oldDefault)}, router, newDefault)

	require.NoError(t, f.follow(context.Background()))

	require.Len(t, router.commands, 1)
	require.Equal(t, commands.CMD_DISPLAY_PLAYLIST, router.commands[0].Type)
	require.Equal(t, newDefault, router.commands[0].Arguments["playlistUrl"])
	// The router's send carries the condition: a host that has moved on refuses.
	moved := playing("https://feed.example/mine")
	moved.Instance, moved.Generation, moved.Revision, moved.Host = "i", 1, 1, "responsive"
	reply, err := (&playercontrol.Native{Player: &followPlayer{state: moved}}).Send(router.ctx, commands.Command{
		Type:      commands.CMD_DISPLAY_PLAYLIST,
		Arguments: map[string]any{"dp1_call": map[string]any{"items": []any{}}, "playlistUrl": newDefault},
	})
	require.NoError(t, err)
	require.Equal(t, "playlist_changed", reply.(map[string]any)["message"].(map[string]any)["code"])
	require.Equal(t, newDefault, recorded(t, f))

	// The pointer has not moved since: nothing more to do.
	require.NoError(t, f.follow(context.Background()))
	require.Len(t, router.commands, 1)
}

func TestFollowLeavesWhatElseIsPlaying(t *testing.T) {
	stopped := playing(oldDefault)
	stopped.Stopped = true
	for name, state := range map[string]playerlink.Snapshot{
		"another playlist": playing("https://feed.example/mine"),
		"an inline cast":   playing(""),
		"nothing":          {},
		"a stopped cast":   stopped,
	} {
		t.Run(name, func(t *testing.T) {
			router := &followRouter{}
			f := newFollower(t, &followPlayer{state: state}, router, newDefault)
			require.NoError(t, f.follow(context.Background()))
			require.Empty(t, router.commands)
			require.Equal(t, newDefault, recorded(t, f))
		})
	}
}

// A replace would cancel a cast the user has waiting, so the switch waits and
// the old record stays for the next pass.
func TestFollowWaitsForAPendingCast(t *testing.T) {
	scheduled := playing(oldDefault)
	scheduled.Schedule = json.RawMessage(`{"atMs":1}`)
	timed := playing(oldDefault)
	other := "https://feed.example/later"
	timed.CohortPlaylistURL = &other
	timed.CohortWaiting = true
	old := oldDefault
	// The old default itself is still to come, with nothing or something else
	// on screen meanwhile.
	waiting := playerlink.Snapshot{CohortPlaylistURL: &old, CohortWaiting: true, WaitingSource: &playerlink.WaitingSource{PlaylistURL: oldDefault}}
	queuedUnder := playing("https://feed.example/mine")
	queuedUnder.CohortPlaylistURL = &old
	queuedUnder.CohortWaiting = true
	scheduledUnder := playing("https://feed.example/mine")
	scheduledUnder.Schedule = json.RawMessage(`{"atMs":1,"playlistUrl":"` + oldDefault + `"}`)
	// A new timed cast of the URL on screen, none of it due yet.
	queuedOverItself := playing(oldDefault)
	queuedOverItself.CohortPlaylistURL = &old
	queuedOverItself.CohortWaiting = true
	for name, state := range map[string]playerlink.Snapshot{
		"scheduled": scheduled, "timed": timed, "waiting for its first item": waiting,
		"timed cast of the old default still to come": queuedOverItself,
		"old default queued under another":            queuedUnder, "old default scheduled": scheduledUnder,
	} {
		t.Run(name, func(t *testing.T) {
			router := &followRouter{}
			f := newFollower(t, &followPlayer{state: state}, router, newDefault)
			require.NoError(t, f.follow(context.Background()))
			require.Empty(t, router.commands)
			require.Equal(t, oldDefault, recorded(t, f))
		})
	}
}

// The default playlist may itself be timed; its own plan holds nothing back.
func TestFollowSwitchesATimedDefault(t *testing.T) {
	state := playing(oldDefault)
	own := oldDefault
	state.CohortPlaylistURL = &own
	router := &followRouter{}
	f := newFollower(t, &followPlayer{state: state}, router, newDefault)
	require.NoError(t, f.follow(context.Background()))
	require.Len(t, router.commands, 1)
}

// A timed default refused with nothing on screen is still named as the waiting
// source, but nothing of it can arrive any more.
func TestFollowSwitchesAFailedTimedDefault(t *testing.T) {
	old := oldDefault
	state := playerlink.Snapshot{CohortPlaylistURL: &old, WaitingSource: &playerlink.WaitingSource{PlaylistURL: oldDefault}}
	router := &followRouter{}
	f := newFollower(t, &followPlayer{state: state}, router, newDefault)
	require.NoError(t, f.follow(context.Background()))
	require.Len(t, router.commands, 1)
}

// A timed cast that failed for good is still named by the player. It holds back
// neither the switch nor the record, whichever playlist it came from.
func TestFollowIgnoresATimedCastThatCanNoLongerArrive(t *testing.T) {
	for name, tc := range map[string]struct {
		screen, cohort string
		switched       int
	}{
		"of another source over the default": {oldDefault, "https://feed.example/later", 1},
		"of the default under another":       {"https://feed.example/mine", oldDefault, 0},
	} {
		t.Run(name, func(t *testing.T) {
			state := playing(tc.screen)
			cohort := tc.cohort
			state.CohortPlaylistURL = &cohort
			router := &followRouter{}
			f := newFollower(t, &followPlayer{state: state}, router, newDefault)
			require.NoError(t, f.follow(context.Background()))
			require.Len(t, router.commands, tc.switched)
			require.Equal(t, newDefault, recorded(t, f))
		})
	}
}

func TestFollowRetriesAFailedSwitch(t *testing.T) {
	for name, router := range map[string]*followRouter{
		"unreachable": {refuse: errors.New("fetch failed")},
		"refused":     {notOK: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFollower(t, &followPlayer{state: playing(oldDefault)}, router, newDefault)
			require.Error(t, f.follow(context.Background()))
			require.Equal(t, oldDefault, recorded(t, f))
			require.Error(t, f.follow(context.Background()))
			require.Len(t, router.commands, 2)
		})
	}
}

func TestFollowIgnoresAnUnreadablePointerAndAnAbsentPlayer(t *testing.T) {
	router := &followRouter{}
	f := newFollower(t, &followPlayer{state: playing(oldDefault)}, router, newDefault)
	f.pointer = func(context.Context) (string, error) { return "", errors.New("display.json: 404") }
	require.Error(t, f.follow(context.Background()))

	f.player = &followPlayer{err: errors.New("no socket")}
	require.ErrorIs(t, f.follow(context.Background()), errDefaultFollowPlayerNotReady)
	require.Empty(t, router.commands)
	require.Equal(t, oldDefault, recorded(t, f))
}

func TestFollowWithoutARecordStartsFromTheBuiltInDefault(t *testing.T) {
	router := &followRouter{}
	f := newFollower(t, &followPlayer{state: playing(nativeDefaultPlaylistURL)}, router, newDefault)
	f.record = &defaultRecord{path: filepath.Join(t.TempDir(), "default-playlist")}
	require.NoError(t, f.follow(context.Background()))
	require.Len(t, router.commands, 1)
	require.Equal(t, newDefault, recorded(t, f))
}

func TestOnlyAPushThePlayerTookIsRecorded(t *testing.T) {
	for name, tc := range map[string]struct {
		router *followRouter
		want   []string
	}{
		"taken":   {&followRouter{}, []string{oldDefault}},
		"refused": {&followRouter{notOK: true}, nil},
		"failed":  {&followRouter{refuse: errors.New("x")}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			var pushed []string
			player := &playercontrol.Native{Player: &followPlayer{}}
			wireNativeDefault(player, tc.router, func(context.Context) string { return oldDefault }, func(url string) { pushed = append(pushed, url) })
			_, _ = player.Default(context.Background(), false)
			require.Equal(t, tc.want, pushed)
		})
	}
}
