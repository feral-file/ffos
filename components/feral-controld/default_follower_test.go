package main

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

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
	// player is what the follower sees, and so what the host has on screen.
	player *followPlayer
	// onCast is what the host does with a cast it accepts.
	onCast func()
}

func (r *followRouter) Process(ctx context.Context, c commands.Command) (any, error) {
	r.ctx = ctx
	r.commands = append(r.commands, c)
	if r.refuse != nil {
		return nil, r.refuse
	}
	if r.notOK {
		return map[string]any{"message": map[string]any{"ok": false}}, nil
	}
	// The host's side of an accepted cast, through the real send: it runs what
	// travels on ctx. The URL check it also makes is pinned on its own below.
	c.Arguments = map[string]any{"dp1_call": map[string]any{"items": []any{}}, "playlistUrl": c.Arguments["playlistUrl"]}
	return (&playercontrol.Native{Player: &takingHost{state: r.player.state, onCast: r.onCast}}).Send(ctx, c)
}

// takingHost accepts a replace over what the follower saw.
type takingHost struct {
	playercontrol.Player
	state  playerlink.Snapshot
	onCast func()
}

func (h *takingHost) Snapshot(context.Context) (playerlink.Snapshot, error) {
	state := h.state
	state.Instance, state.Generation, state.Revision, state.Host = "i", 1, 1, "responsive"
	return state, nil
}

func (h *takingHost) Call(_ context.Context, _ string, _, out any, _ *playerlink.Preconditions) error {
	if h.onCast != nil {
		h.onCast()
	}
	*out.(*playerlink.Receipt) = playerlink.Receipt{Outcome: "accepted", Generation: 2}
	return nil
}

func playing(url string) playerlink.Snapshot {
	return playerlink.Snapshot{PlaylistURL: url, PlaylistRef: &playerlink.PlaylistRef{ItemCount: 1}}
}

func newFollower(t *testing.T, player *followPlayer, router *followRouter, pointer string) *defaultFollower {
	t.Helper()
	record := testRecord(t)
	require.NoError(t, record.seed(oldDefault))
	router.player = player
	return &defaultFollower{
		player:  player,
		router:  router,
		pointer: func(context.Context) (string, error) { return pointer, nil },
		record:  record,
		logger:  zap.NewNop(),
	}
}

func testRecord(t *testing.T) *defaultRecord {
	t.Helper()
	return &defaultRecord{path: filepath.Join(t.TempDir(), "state", "default-playlist")}
}

func recorded(t *testing.T, f *defaultFollower) string {
	t.Helper()
	// A second record over the same file is what a restarted daemon reads.
	url, _, _, err := (&defaultRecord{path: f.record.path}).read()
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

// display.json moves again while a timed default is still to come: once that one
// takes the wall it is the default, and the device goes on to the newest.
func TestFollowMovesOnFromADefaultThatLandedLate(t *testing.T) {
	const newest = "https://feed.example/api/v1/playlists/newest"
	for name, pointer := range map[string]string{"moved on": newest, "moved back": oldDefault} {
		t.Run(name, func(t *testing.T) {
			player := &followPlayer{state: playing(oldDefault)}
			router := &followRouter{}
			router.onCast = func() { player.state.CohortWaiting = true }
			f := newFollower(t, player, router, newDefault)
			require.NoError(t, f.follow(context.Background()))

			f.pointer = func(context.Context) (string, error) { return pointer, nil }
			require.NoError(t, f.follow(context.Background()))
			require.Len(t, router.commands, 1, "waits for the pending cast")

			player.state = playing(newDefault)
			router.onCast = func() { player.state = playing(pointer) }
			require.NoError(t, f.follow(context.Background()))
			require.Len(t, router.commands, 2)
			require.Equal(t, pointer, router.commands[1].Arguments["playlistUrl"])
			require.Equal(t, pointer, recorded(t, f))
		})
	}
}

// A sent default that has landed is kept when another one is sent over it
// before any pass saw it.
func TestADefaultSentOverALandedOneKeepsIt(t *testing.T) {
	record := testRecord(t)
	require.NoError(t, record.seed(oldDefault))
	never := func(string) bool { return false }
	require.NoError(t, record.cast(newDefault, never))
	onNew := func(u string) bool { return u == newDefault }
	require.NoError(t, record.cast("https://feed.example/later", onNew))
	shown, sent, _, err := record.read()
	require.NoError(t, err)
	require.Equal(t, newDefault, shown)
	require.Equal(t, "https://feed.example/later", sent)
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
	f.record = testRecord(t)
	require.NoError(t, f.follow(context.Background()))
	require.Len(t, router.commands, 1)
	require.Equal(t, newDefault, recorded(t, f))
}

// castHost is a host and the router in front of it: one cast at a time goes
// through playercontrol.Native.Send, as under the router's player-push lock.
type castHost struct {
	playercontrol.Player
	push sync.Mutex

	mu sync.Mutex
	// state is what the host answers, on screen under the URL last cast.
	state playerlink.Snapshot
	err   error
	// remoteErr refuses the replace.
	remoteErr error
	// goneAfterCast makes the player unreadable once it has taken the replace.
	goneAfterCast bool
	// stall holds up the snapshot that follows the first replace.
	stall, stalling  bool
	stalled, release chan struct{}
}

func newCastHost(state playerlink.Snapshot) *castHost {
	state.Instance, state.Generation, state.Revision, state.Host = "i", 1, 1, "responsive"
	return &castHost{state: state, stalled: make(chan struct{}), release: make(chan struct{})}
}

func (h *castHost) Snapshot(context.Context) (playerlink.Snapshot, error) {
	h.mu.Lock()
	state, err, stalling := h.state, h.err, h.stalling
	h.stalling = false
	h.mu.Unlock()
	if stalling {
		close(h.stalled)
		<-h.release
	}
	return state, err
}

func (h *castHost) Call(_ context.Context, _ string, _, out any, _ *playerlink.Preconditions) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.remoteErr != nil {
		return h.remoteErr
	}
	h.stalling, h.stall = h.stall, false
	if h.goneAfterCast {
		h.err = errors.New("no socket")
	}
	*out.(*playerlink.Receipt) = playerlink.Receipt{Outcome: "accepted", Generation: 2}
	return nil
}

func (h *castHost) Process(ctx context.Context, c commands.Command) (any, error) {
	h.push.Lock()
	defer h.push.Unlock()
	h.mu.Lock()
	if h.remoteErr == nil && h.state.PlaylistRef != nil && !h.state.CohortWaiting {
		h.state.PlaylistURL, _ = c.Arguments["playlistUrl"].(string)
	}
	h.mu.Unlock()
	c.Arguments["dp1_call"] = map[string]any{"items": []any{}}
	delete(c.Arguments, "onlyIfNoPlaylist")
	return (&playercontrol.Native{Player: h}).Send(ctx, c)
}

func pushDefault(t *testing.T, host *castHost, url string, record *defaultRecord) {
	player := &playercontrol.Native{Player: host}
	wireNativeDefault(player, host, func(context.Context) string { return url }, record, zap.NewNop())
	_, _ = player.Default(context.Background(), false)
}

// A push is the default once it is on the wall. One held for later, or that the
// player could not be asked about, is kept as sent for the follower to see.
func TestAPushIsTheDefaultOnlyOnceItIsOnTheWall(t *testing.T) {
	// A timed default over another work: taken, not yet on screen.
	deferred := playing("https://feed.example/mine")
	deferred.CohortWaiting = true
	blank := playerlink.Snapshot{CohortWaiting: true, WaitingSource: &playerlink.WaitingSource{PlaylistURL: newDefault}}
	unreadable := newCastHost(playing(oldDefault))
	unreadable.goneAfterCast = true
	refused := newCastHost(playing(oldDefault))
	refused.remoteErr = &playerlink.RemoteError{Code: "content_blocked"}
	for name, tc := range map[string]struct {
		host        *castHost
		shown, sent string
	}{
		"on screen":         {newCastHost(playing(oldDefault)), newDefault, ""},
		"player unreadable": {unreadable, nativeDefaultPlaylistURL, newDefault},
		"waiting on blank":  {newCastHost(blank), nativeDefaultPlaylistURL, newDefault},
		"held for later":    {newCastHost(deferred), nativeDefaultPlaylistURL, newDefault},
		"refused":           {refused, nativeDefaultPlaylistURL, ""},
	} {
		t.Run(name, func(t *testing.T) {
			record := testRecord(t)
			pushDefault(t, tc.host, newDefault, record)
			shown, sent, _, err := record.read()
			require.NoError(t, err)
			require.Equal(t, tc.shown, shown)
			require.Equal(t, tc.sent, sent)
		})
	}
}

// A push that lands while another is still being confirmed waits for it, so the
// record names what was put on the wall last.
func TestDefaultPushesAreRecordedInTheOrderOfPlayback(t *testing.T) {
	host := newCastHost(playing(oldDefault))
	host.stall = true
	record := testRecord(t)
	first, later := make(chan struct{}), make(chan struct{})
	go func() { defer close(first); pushDefault(t, host, newDefault, record) }()
	<-host.stalled
	go func() { defer close(later); pushDefault(t, host, oldDefault, record) }()
	select {
	case <-later:
	case <-time.After(50 * time.Millisecond):
	}
	close(host.release)
	<-first
	<-later
	url, _, _, err := record.read()
	require.NoError(t, err)
	require.Equal(t, oldDefault, url)
}
