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
	// onCast is what the host does with a cast it accepts.
	onCast func()
}

func (r *followRouter) Process(ctx context.Context, c commands.Command) (any, error) {
	r.ctx = ctx
	r.commands = append(r.commands, c)
	if r.refuse != nil {
		return nil, r.refuse
	}
	if !r.notOK && r.onCast != nil {
		r.onCast()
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
	url, _, _, err := (&defaultRecord{path: f.record.path}).load()
	require.NoError(t, err)
	return url
}

func TestFollowSwitchesADeviceOnTheOldDefault(t *testing.T) {
	player := &followPlayer{state: playing(oldDefault)}
	router := &followRouter{onCast: func() { player.state = playing(newDefault) }}
	f := newFollower(t, player, router, newDefault)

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
			// Never seen on the wall: coming back to the old one still moves.
			require.Equal(t, oldDefault, recorded(t, f))
		})
	}
}

// A replace would cancel a cast the user has waiting, so the switch waits and
// the old record stays for the next pass.
func TestFollowWaitsForAPendingCast(t *testing.T) {
	scheduled := playing(oldDefault)
	scheduled.Schedule = json.RawMessage(`{"atMs":1}`)
	timed := playing(oldDefault)
	timed.CohortWaiting = true
	// Nothing on screen yet: the old default is the waiting source.
	waiting := playerlink.Snapshot{CohortWaiting: true, WaitingSource: &playerlink.WaitingSource{PlaylistURL: oldDefault}}
	for name, state := range map[string]playerlink.Snapshot{
		"scheduled": scheduled, "timed": timed, "waiting for its first item": waiting,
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

// The old default still to come under another playlist is recognized once it
// takes the screen.
func TestFollowSwitchesAQueuedOldDefaultOnceItShows(t *testing.T) {
	queued := playing("https://feed.example/mine")
	queued.CohortWaiting = true
	player := &followPlayer{state: queued}
	router := &followRouter{onCast: func() { player.state = playing(newDefault) }}
	f := newFollower(t, player, router, newDefault)
	require.NoError(t, f.follow(context.Background()))
	require.Empty(t, router.commands)

	player.state = playing(oldDefault)
	require.NoError(t, f.follow(context.Background()))
	require.Len(t, router.commands, 1)
	require.Equal(t, newDefault, recorded(t, f))
}

// A timed new default is accepted while the old one stays up. The record waits
// for it to show, so one refused at its time is sent again.
func TestFollowRecordsADeferredDefaultOnlyOnceItShows(t *testing.T) {
	player := &followPlayer{state: playing(oldDefault)}
	router := &followRouter{}
	router.onCast = func() { player.state.CohortWaiting = true }
	f := newFollower(t, player, router, newDefault)

	require.NoError(t, f.follow(context.Background()))
	require.Equal(t, oldDefault, recorded(t, f))
	require.NoError(t, f.follow(context.Background()))
	require.Len(t, router.commands, 1, "still to come: not sent again")

	player.state.CohortWaiting = false // refused at its last activation
	require.NoError(t, f.follow(context.Background()))
	require.Len(t, router.commands, 2)

	player.state = playing(newDefault)
	require.NoError(t, f.follow(context.Background()))
	require.Len(t, router.commands, 2)
	require.Equal(t, newDefault, recorded(t, f))
}

// On a screen that never showed anything the player names the timed cast it
// still waits for. That one has not reached the wall either.
func TestFollowDoesNotRecordAWaitingDefaultOnABlankScreen(t *testing.T) {
	state := playerlink.Snapshot{CohortWaiting: true, WaitingSource: &playerlink.WaitingSource{PlaylistURL: newDefault}}
	f := newFollower(t, &followPlayer{state: state}, &followRouter{}, newDefault)
	require.NoError(t, f.follow(context.Background()))
	require.Equal(t, oldDefault, recorded(t, f))
}

// A default push that lands while a pass is deciding wins over that pass.
func TestFollowDoesNotOverwriteANewerDefaultPush(t *testing.T) {
	player := &followPlayer{state: playing(oldDefault)}
	router := &followRouter{}
	f := newFollower(t, player, router, newDefault)
	router.onCast = func() {
		player.state = playing(newDefault)
		require.NoError(t, f.record.save("https://feed.example/pushed"))
	}
	require.NoError(t, f.follow(context.Background()))
	require.Equal(t, "https://feed.example/pushed", recorded(t, f))
}

// A timed default refused with nothing on screen is still named as the waiting
// source, but nothing of it can arrive any more.
func TestFollowSwitchesAFailedTimedDefault(t *testing.T) {
	state := playerlink.Snapshot{WaitingSource: &playerlink.WaitingSource{PlaylistURL: oldDefault}}
	router := &followRouter{}
	f := newFollower(t, &followPlayer{state: state}, router, newDefault)
	require.NoError(t, f.follow(context.Background()))
	require.Len(t, router.commands, 1)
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
	player := &followPlayer{state: playing(nativeDefaultPlaylistURL)}
	router := &followRouter{onCast: func() { player.state = playing(newDefault) }}
	f := newFollower(t, player, router, newDefault)
	f.record = &defaultRecord{path: filepath.Join(t.TempDir(), "default-playlist")}
	require.NoError(t, f.follow(context.Background()))
	require.Len(t, router.commands, 1)
	require.Equal(t, newDefault, recorded(t, f))
}

func TestOnlyAPushThatReachedTheWallIsRecorded(t *testing.T) {
	// A timed default over another work: taken, not yet on screen.
	deferred := playing("https://feed.example/mine")
	deferred.CohortWaiting = true
	blank := playerlink.Snapshot{CohortWaiting: true, WaitingSource: &playerlink.WaitingSource{PlaylistURL: oldDefault}}
	for name, tc := range map[string]struct {
		router *followRouter
		player *followPlayer
		want   []string
	}{
		"on screen":         {&followRouter{}, &followPlayer{state: playing(oldDefault)}, []string{oldDefault}},
		"player unreadable": {&followRouter{}, &followPlayer{err: errors.New("no socket")}, []string{oldDefault}},
		"waiting on blank":  {&followRouter{}, &followPlayer{state: blank}, nil},
		"held for later":    {&followRouter{}, &followPlayer{state: deferred}, nil},
		"refused":           {&followRouter{notOK: true}, &followPlayer{state: playing(oldDefault)}, nil},
		"failed":            {&followRouter{refuse: errors.New("x")}, &followPlayer{state: playing(oldDefault)}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			var pushed []string
			player := &playercontrol.Native{Player: tc.player}
			wireNativeDefault(player, tc.router, func(context.Context) string { return oldDefault }, func(url string) { pushed = append(pushed, url) })
			_, _ = player.Default(context.Background(), false)
			require.Equal(t, tc.want, pushed)
		})
	}
}
