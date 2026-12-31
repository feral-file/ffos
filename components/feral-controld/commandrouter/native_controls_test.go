package commandrouter_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/feral-file/ffos-user/components/feral-controld/commandrouter"
	"github.com/feral-file/ffos-user/components/feral-controld/commands"
	"github.com/feral-file/ffos-user/components/feral-controld/control"
	"github.com/feral-file/ffos-user/components/feral-controld/playerlink"
)

type controlPlayer struct {
	state       playerlink.Snapshot
	err         error
	snapshotErr error
	call        func(string, any, *playerlink.Preconditions)
	calls       int
	applied     bool
}

func (p *controlPlayer) Snapshot(context.Context) (playerlink.Snapshot, error) {
	return p.state, p.snapshotErr
}
func (p *controlPlayer) SnapshotWithPlaylists(ctx context.Context) (playerlink.Snapshot, error) {
	return p.Snapshot(ctx)
}
func (p *controlPlayer) Call(_ context.Context, method string, params, result any, expected *playerlink.Preconditions) error {
	p.calls++
	if p.call != nil {
		p.call(method, params, expected)
	}
	if p.err != nil {
		return p.err
	}
	occurrence := "showing-one"
	floor := uint64(7)
	*result.(*playerlink.Receipt) = playerlink.Receipt{Outcome: "accepted", Generation: 2, Revision: 8, Occurrence: &occurrence, AcceptedCompositionRevision: &floor}
	if p.applied {
		*result.(*playerlink.Receipt) = playerlink.Receipt{Outcome: "applied", Generation: 2, Revision: 7}
	}
	return nil
}
func controlSnapshot() playerlink.Snapshot {
	item := json.RawMessage(`{"source":"https://example.org/same"}`)
	selected := &playerlink.Occurrence{ID: "showing-one", Generation: 2, Index: 0, Stage: "presented", NavigationCommitted: true, Item: item}
	presented := *selected
	return playerlink.Snapshot{Instance: "host-one", Generation: 2, Revision: 7, Host: "responsive", Selected: selected, Presented: &presented, PresentedPlaylist: json.RawMessage(`{"items":[{"source":"https://example.org/same"}]}`)}
}
func TestClearDisplayCacheRequiresOwnerAndAppliedReceipt(t *testing.T) {
	ts := setup(t)
	command := commands.Command{Type: commands.CMD_CLEAR_DISPLAY_CACHE}
	p := &controlPlayer{state: controlSnapshot()}
	commandrouter.SetNativeControls(ts.handler, p)

	_, err := ts.handler.Process(ts.ctx, command)
	require.ErrorIs(t, err, commandrouter.ErrPermissionDenied)
	for _, role := range []control.Role{control.RoleDisplay, control.RoleController} {
		ctx := control.WithPrincipal(ts.ctx, control.Principal{Role: role})
		_, err = ts.handler.Process(ctx, command)
		require.ErrorIs(t, err, commandrouter.ErrPermissionDenied)
	}
	require.Zero(t, p.calls)

	owner := control.WithPrincipal(ts.ctx, control.Principal{Role: control.RoleOwner})
	invalid := command
	invalid.Arguments = map[string]any{"path": "/"}
	got, err := ts.handler.Process(owner, invalid)
	require.NoError(t, err)
	require.Equal(t, "invalid_params", got.(map[string]any)["message"].(map[string]any)["code"])
	require.Zero(t, p.calls)

	p.call = func(method string, params any, expected *playerlink.Preconditions) {
		require.Equal(t, "artworkCache.clear", method)
		require.Empty(t, params)
		require.Equal(t, &playerlink.Preconditions{Instance: "host-one", Generation: 2, RequiredCapability: "artworkCache.clear.v1"}, expected)
	}
	got, err = ts.handler.Process(owner, command)
	require.NoError(t, err)
	require.Equal(t, "outcome_unknown", got.(map[string]any)["message"].(map[string]any)["code"])
	require.Equal(t, 1, p.calls)
	p.applied = true
	ts.mockStatusPoller.EXPECT().ForceRefresh().Times(1)
	got, err = ts.handler.Process(owner, command)
	require.NoError(t, err)
	reply := got.(map[string]any)["message"].(map[string]any)
	require.Equal(t, true, reply["ok"])
	require.Equal(t, "applied", reply["outcome"])
}

func TestArtworkPermissionsAreOwnerOnly(t *testing.T) {
	ts := setup(t)
	p := &controlPlayer{state: controlSnapshot()}
	off := false
	p.state.ArtworkPermissions.Gamepad = &off
	commandrouter.SetNativeControls(ts.handler, p)
	for _, command := range []commands.Command{
		{Type: commands.CMD_GET_ARTWORK_PERMISSIONS},
		{Type: commands.CMD_SET_ARTWORK_PERMISSIONS, Arguments: map[string]any{"gamepad": true}},
	} {
		_, err := ts.handler.Process(ts.ctx, command)
		require.ErrorIs(t, err, commandrouter.ErrPermissionDenied, "plaintext %s", command.Type)
		for _, role := range []control.Role{control.RoleDisplay, control.RoleController} {
			ctx := control.WithPrincipal(ts.ctx, control.Principal{Role: role})
			_, err = ts.handler.Process(ctx, command)
			require.ErrorIs(t, err, commandrouter.ErrPermissionDenied, "%s as %s", command.Type, role)
		}
	}
	require.Zero(t, p.calls)
}

func TestArtworkPermissionsReadAndSet(t *testing.T) {
	ts := setup(t)
	owner := control.WithPrincipal(ts.ctx, control.Principal{Role: control.RoleOwner})
	// Decoded from the player's own JSON, so the field name is covered too.
	p := &controlPlayer{state: controlSnapshot()}
	commandrouter.SetNativeControls(ts.handler, p)
	process := func(name commands.Type, args map[string]any) map[string]any {
		t.Helper()
		got, err := ts.handler.Process(owner, commands.Command{Type: name, Arguments: args})
		require.NoError(t, err)
		return got.(map[string]any)["message"].(map[string]any)
	}

	// A player without the grant: nothing is sent to it.
	require.NoError(t, json.Unmarshal([]byte(`{"artworkPermissions":{"autoplay":true,"camera":true}}`), &p.state))
	require.Equal(t, "unsupported", process(commands.CMD_GET_ARTWORK_PERMISSIONS, nil)["code"])
	require.Equal(t, "unsupported", process(commands.CMD_SET_ARTWORK_PERMISSIONS, map[string]any{"gamepad": true})["code"])
	require.Zero(t, p.calls)

	require.NoError(t, json.Unmarshal([]byte(`{"artworkPermissions":{"autoplay":true,"camera":true,"gamepad":false}}`), &p.state))
	require.Equal(t, map[string]any{"ok": true, "artworkPermissions": map[string]any{"gamepad": false}},
		process(commands.CMD_GET_ARTWORK_PERMISSIONS, nil))
	require.Equal(t, "invalid_params", process(commands.CMD_GET_ARTWORK_PERMISSIONS, map[string]any{"gamepad": true})["code"])
	for _, args := range []map[string]any{
		nil, {"gamepad": "true"}, {"gamepad": nil}, {"camera": true}, {"gamepad": true, "camera": true},
	} {
		require.Equal(t, "invalid_params", process(commands.CMD_SET_ARTWORK_PERMISSIONS, args)["code"], "%v", args)
	}
	require.Zero(t, p.calls)

	for i, applied := range []bool{false, true} { // the player restarts a work on screen, or has none
		p.applied = applied
		p.call = func(method string, params any, expected *playerlink.Preconditions) {
			require.Equal(t, "artworkPermissions.set", method)
			require.Equal(t, map[string]any{"gamepad": !applied}, params)
			require.Equal(t, &playerlink.Preconditions{Instance: "host-one", Generation: 2}, expected)
		}
		ts.mockStatusPoller.EXPECT().ForceRefresh().Times(1)
		require.Equal(t, true, process(commands.CMD_SET_ARTWORK_PERMISSIONS, map[string]any{"gamepad": !applied})["ok"])
		require.Equal(t, i+1, p.calls)
	}
}

func TestNativeControlTranslation(t *testing.T) {
	cases := []struct {
		name, method string
		args, want   map[string]any
	}{
		{"refreshArtwork", "playback.refresh", nil, map[string]any{}},
		{"moveToArtwork", "playback.select", map[string]any{"index": float64(1)}, map[string]any{"index": float64(1)}},
		{"setShuffle", "playback.mode", map[string]any{"enabled": true}, map[string]any{"shuffle": true}},
		{"setLoop", "playback.mode", map[string]any{"mode": "one"}, map[string]any{"loop": "one"}},
		{"updateDefaultDuration", "settings.set", nil, map[string]any{"durationSeconds": nil}},
		{"updateDefaultDuration", "settings.set", map[string]any{"durationSeconds": float64(30)}, map[string]any{"durationSeconds": float64(30)}},
		{"updateArtFraming", "settings.set", map[string]any{"frameConfig": float64(1)}, map[string]any{"scaling": "fill"}},
		{"updateDisplaySettings", "settings.set", map[string]any{"isSaved": true, "framing": "artwork", "tombstone": "on"}, map[string]any{"framing": "artwork", "tombstone": "on"}},
		{"updateDisplaySettings", "presentation.set", map[string]any{"isSaved": false, "margin": "10%"}, map[string]any{"occurrence": "showing-one", "display": map[string]any{"margin": "10%"}}},
		{"updateDisplaySettings", "presentation.set", map[string]any{"isSaved": false, "showingKey": "showing-one", "scaling": "fit", "background": "#112233"}, map[string]any{"occurrence": "showing-one", "display": map[string]any{"scaling": "fit", "background": "#112233"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ts := setup(t)
			p := &controlPlayer{state: controlSnapshot()}
			p.call = func(method string, params any, expected *playerlink.Preconditions) {
				require.Equal(t, tc.method, method)
				require.Equal(t, tc.want, params)
				require.Equal(t, &playerlink.Preconditions{Instance: "host-one", Generation: 2}, expected)
			}
			commandrouter.SetNativeControls(ts.handler, p)
			ts.mockStatusPoller.EXPECT().ForceRefresh().Times(1)
			got, err := ts.handler.Process(ts.ctx, commands.Command{Type: commands.Type(tc.name), Arguments: tc.args})
			require.NoError(t, err)
			reply := got.(map[string]any)["message"].(map[string]any)
			require.Equal(t, true, reply["ok"])
			require.Equal(t, "accepted", reply["outcome"])
			require.Equal(t, uint64(7), reply["acceptedCompositionRevision"])
			require.Equal(t, 1, p.calls)
		})
	}
}
func TestNativeControlsRejectWrongShowingAndFields(t *testing.T) {
	cases := []struct {
		name     string
		args     map[string]any
		incoming bool
		code     string
	}{
		{"same URL other occurrence", map[string]any{"isSaved": false, "showingKey": "previous-occurrence", "scaling": "fit"}, false, "stale_occurrence"},
		{"keyless while loading", map[string]any{"isSaved": false, "margin": 20}, true, "stale_occurrence"},
		{"framing preview", map[string]any{"isSaved": false, "framing": "fill"}, false, "invalid_params"},
		{"label preview", map[string]any{"isSaved": false, "tombstone": "off"}, false, "invalid_params"},
		{"no values", map[string]any{"isSaved": true}, false, "invalid_params"},
		{"missing saved flag", map[string]any{"scaling": "fit"}, false, "invalid_params"},
		{"unknown mixed with valid", map[string]any{"isSaved": true, "scaling": "fill", "unrecognized": true}, false, "invalid_params"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ts := setup(t)
			p := &controlPlayer{state: controlSnapshot()}
			if tc.incoming {
				p.state.Selected.ID = "incoming"
			}
			commandrouter.SetNativeControls(ts.handler, p)
			got, err := ts.handler.Process(ts.ctx, commands.Command{Type: "updateDisplaySettings", Arguments: tc.args})
			require.NoError(t, err)
			reply := got.(map[string]any)["message"].(map[string]any)
			require.Equal(t, false, reply["ok"])
			require.Equal(t, tc.code, reply["code"])
			require.Zero(t, p.calls)
		})
	}
}
func TestNativeControlFailuresDoNotFallBackOrRetry(t *testing.T) {
	for _, failure := range []error{&playerlink.RemoteError{Code: "stale_generation", Message: "cast changed"}, &playerlink.RemoteError{Code: "storage_unavailable", Message: "disk full"}, errors.New("transport closed")} {
		t.Run(failure.Error(), func(t *testing.T) {
			ts := setup(t)
			p := &controlPlayer{state: controlSnapshot(), err: failure}
			commandrouter.SetNativeControls(ts.handler, p)
			got, err := ts.handler.Process(ts.ctx, commands.Command{Type: "setLoop", Arguments: map[string]any{"mode": "one"}})
			var remote *playerlink.RemoteError
			if errors.As(failure, &remote) {
				require.NoError(t, err)
				reply := got.(map[string]any)["message"].(map[string]any)
				require.Equal(t, false, reply["ok"])
				require.Equal(t, remote.Code, reply["code"])
			} else {
				require.NoError(t, err)
				require.Equal(t, "outcome_unknown", got.(map[string]any)["message"].(map[string]any)["code"])
			}
			require.Equal(t, 1, p.calls)
		})
	}
	ts := setup(t)
	got, err := ts.handler.Process(ts.ctx, commands.Command{Type: "setLoop", Arguments: map[string]any{"mode": "one"}})
	require.NoError(t, err)
	require.Equal(t, "unavailable", got.(map[string]any)["message"].(map[string]any)["code"])
}

// Opt-in hardware test: the caller must prepare an isolated two-item fixture.
// This never targets an ordinary user playlist or the production socket.
func TestNativeControlsDevice(t *testing.T) {
	path := os.Getenv("FF_NATIVE_CONTROLS_TEST_SOCKET")
	if path == "" {
		t.Skip("isolated FF1 controls fixture required")
	}
	client := playerlink.New(path)
	defer func() { _ = client.Close() }()
	ctx := context.Background()
	before, err := client.SnapshotWithPlaylists(ctx)
	require.NoError(t, err)
	var playlist struct {
		ID string `json:"id"`
	}
	require.NoError(t, json.Unmarshal(before.Playlist, &playlist))
	require.Equal(t, "controld-controls-test", playlist.ID)
	require.NotNil(t, before.Presented)
	ts := setup(t)
	commandrouter.SetNativeControls(ts.handler, client)
	ts.mockStatusPoller.EXPECT().ForceRefresh().AnyTimes()
	send := func(name string, args map[string]any) map[string]any {
		t.Helper()
		got, err := ts.handler.Process(ctx, commands.Command{Type: commands.Type(name), Arguments: args})
		require.NoError(t, err)
		return got.(map[string]any)["message"].(map[string]any)
	}
	require.Equal(t, true, send("updateDisplaySettings", map[string]any{"isSaved": true, "framing": "artwork", "tombstone": "on"})["ok"])
	require.Equal(t, true, send("updateDefaultDuration", map[string]any{"durationSeconds": float64(120)})["ok"])
	require.Equal(t, true, send("setLoop", map[string]any{"mode": "one"})["ok"])
	require.Equal(t, true, send("setShuffle", map[string]any{"enabled": true})["ok"])
	state, err := client.Snapshot(ctx)
	require.NoError(t, err)
	require.Equal(t, "on", state.Settings.Tombstone)
	require.Equal(t, 120., *state.Settings.DurationSeconds)
	require.Equal(t, "one", state.Loop)
	require.True(t, state.Shuffle)
	old := state.Presented.ID
	require.Equal(t, true, send("moveToArtwork", map[string]any{"index": float64(1)})["ok"])
	require.Eventually(t, func() bool {
		state, err = client.Snapshot(ctx)
		return err == nil && state.Presented != nil && state.Presented.Index == 1 && state.Presented.ID != old
	}, 15*time.Second, 100*time.Millisecond)
	rejected := send("updateDisplaySettings", map[string]any{"isSaved": false, "showingKey": old, "margin": 40})
	require.Equal(t, false, rejected["ok"])
	require.Equal(t, "stale_occurrence", rejected["code"])
	accepted := send("updateDisplaySettings", map[string]any{"isSaved": false, "showingKey": state.Presented.ID, "margin": "10%", "background": "#112233"})
	require.Equal(t, true, accepted["ok"])
	floor := accepted["acceptedCompositionRevision"].(uint64)
	require.Eventually(t, func() bool {
		state, err = client.Snapshot(ctx)
		return err == nil && state.Composition != nil && state.Composition.Revision > floor && string(state.Composition.Display.Margin) == `"10%"` && state.Composition.Display.Background == "#112233"
	}, 10*time.Second, 100*time.Millisecond)
	rejected = send("setShuffle", map[string]any{"enabled": "yes"})
	require.Equal(t, false, rejected["ok"])
	require.Equal(t, "invalid_params", rejected["code"])
	require.Equal(t, true, send("updateDefaultDuration", nil)["ok"])
	state, err = client.Snapshot(ctx)
	require.NoError(t, err)
	require.Nil(t, state.Settings.DurationSeconds)
	prior := state.Presented.ID
	generation := state.Generation
	require.Equal(t, true, send("refreshArtwork", nil)["ok"])
	require.Eventually(t, func() bool {
		state, err = client.Snapshot(ctx)
		return err == nil && state.Presented != nil && state.Presented.ID != prior
	}, 15*time.Second, 100*time.Millisecond)
	require.Equal(t, generation, state.Generation)
	require.Equal(t, 1, state.Presented.Index)
	t.Log("saved settings, loop/shuffle, same-URL occurrence selection, stale preview rejection, composed preview, invalid host parameter, duration reset and refresh passed")
}

func TestNativeControlSnapshotFailureRepliesWithoutMutation(t *testing.T) {
	for _, invalid := range []bool{false, true} {
		t.Run(fmt.Sprint(invalid), func(t *testing.T) {
			ts := setup(t)
			p := &controlPlayer{state: controlSnapshot()}
			code := "unavailable"
			if invalid {
				p.state.Instance = ""
				code = "invalid_response"
			} else {
				p.snapshotErr = errors.New("socket unavailable")
			}
			commandrouter.SetNativeControls(ts.handler, p)
			got, err := ts.handler.Process(ts.ctx, commands.Command{Type: "setLoop", Arguments: map[string]any{"mode": "one"}})
			require.NoError(t, err)
			reply := got.(map[string]any)["message"].(map[string]any)
			require.Equal(t, false, reply["ok"])
			require.Equal(t, code, reply["code"])
			require.Zero(t, p.calls)
		})
	}
}

func TestNativeRefreshWithoutArtwork(t *testing.T) {
	ts := setup(t)
	p := &controlPlayer{state: controlSnapshot()}
	p.state.Selected = nil
	p.state.Presented = nil
	commandrouter.SetNativeControls(ts.handler, p)
	got, err := ts.handler.Process(ts.ctx, commands.Command{Type: commands.CMD_REFRESH_ARTWORK})
	require.NoError(t, err)
	require.Equal(t, "no_artwork", got.(map[string]any)["message"].(map[string]any)["code"])
	require.Zero(t, p.calls)
}

func TestNativeRefreshFailedDevice(t *testing.T) {
	path := os.Getenv("FF_NATIVE_CONTROLS_TEST_SOCKET")
	if path == "" {
		t.Skip("isolated failed-renderer fixture required")
	}
	client := playerlink.New(path)
	defer func() { _ = client.Close() }()
	ctx := context.Background()
	before, err := client.SnapshotWithPlaylists(ctx)
	require.NoError(t, err)
	var playlist struct {
		ID string `json:"id"`
	}
	require.NoError(t, json.Unmarshal(before.Playlist, &playlist))
	require.Equal(t, "controld-refresh-test", playlist.ID)
	require.NotNil(t, before.Selected)
	require.Equal(t, "failed", before.Selected.Stage)
	require.NotNil(t, before.Recovery)
	require.True(t, before.Recovery.Exhausted)
	ts := setup(t)
	commandrouter.SetNativeControls(ts.handler, client)
	ts.mockStatusPoller.EXPECT().ForceRefresh().Times(1)
	got, err := ts.handler.Process(ctx, commands.Command{Type: commands.CMD_REFRESH_ARTWORK})
	require.NoError(t, err)
	reply := got.(map[string]any)["message"].(map[string]any)
	require.Equal(t, true, reply["ok"])
	require.Equal(t, "accepted", reply["outcome"])
	after, err := client.Snapshot(ctx)
	require.NoError(t, err)
	require.NotNil(t, after.Selected)
	require.NotEqual(t, before.Selected.ID, after.Selected.ID)
	require.Equal(t, before.Instance, after.Instance)
	require.Equal(t, before.Generation, after.Generation)
	require.Equal(t, 0, after.Recovery.Attempt)
	require.False(t, after.Recovery.Exhausted)
	require.Eventually(t, func() bool {
		after, err = client.Snapshot(ctx)
		return err == nil && after.Presented != nil && after.Presented.ID != before.Selected.ID
	}, 15*time.Second, 100*time.Millisecond)
	t.Log("refresh accepted after four renderer crashes; host instance/generation preserved and fresh occurrence composed")
}
