package main

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/feral-file/ffos-user/components/feral-controld/mediahealth"
	"github.com/feral-file/ffos-user/components/feral-controld/playerlink"
	"github.com/feral-file/ffos-user/components/feral-controld/status"
)

// A cast that fails for good leaves the previous work on screen, and the
// status reports the failure beside that work's identity. The healthy work
// must not be charged for it, or the player would skip it.
func TestObserveMediaHealth_AFailedCastDoesNotChargeTheWorkOnScreen(t *testing.T) {
	const healthy, dead = "https://healthy.example/w", "https://dead.example/w"
	store, err := mediahealth.Open(filepath.Join(t.TempDir(), "health.db"), mediahealth.Options{})
	require.NoError(t, err)
	svc := mediahealth.New(mediahealth.Config{Store: store, Online: func() bool { return true }})
	t.Cleanup(func() { require.NoError(t, svc.Close()) })
	observe := observeMediaHealth(svc)

	list := func(source string) json.RawMessage {
		return json.RawMessage(`{"dpVersion":"1.0.0","id":"p","title":"t","items":[{"id":"a","source":"` + source + `"}]}`)
	}
	work := func(id, stage, source string) *playerlink.Occurrence {
		return &playerlink.Occurrence{ID: id, Generation: 1, Stage: stage, NavigationCommitted: true, Context: "personal", Item: json.RawMessage(`{"id":"a","source":"` + source + `"}`),
			Display: playerlink.Display{Scaling: "fit", Margin: json.RawMessage(`0`), Background: "#000000"}}
	}
	snapshot := func(selected, presented *playerlink.Occurrence) playerlink.Snapshot {
		return playerlink.Snapshot{Instance: "host", Generation: 1, Revision: 1, Host: "responsive", Loop: "playlist", Context: "personal",
			Playlist: list(dead), PresentedPlaylist: list(healthy), Settings: playerlink.Settings{Framing: "artwork", Tombstone: "timed"},
			Selected: selected, Presented: presented, Recovery: &playerlink.RecoveryStatus{Exhausted: selected.Stage == "failed"}}
	}
	poll := func(s playerlink.Snapshot) *status.PlayerStatus {
		st, err := status.NativePlayerStatus(s)
		require.NoError(t, err)
		observe(st)
		return st
	}
	shown := work("shown", "presented", healthy)
	for range 2 {
		st := poll(snapshot(work("cast", "failed", dead), shown))
		require.Equal(t, 3, *st.RenderStatus, "controllers still see the failed cast")
		healthyOnly := snapshot(shown, shown)
		healthyOnly.Playlist = list(healthy)
		poll(healthyOnly)
	}
	require.Empty(t, svc.BrokenSources())
	record, err := store.Get(healthy)
	require.NoError(t, err)
	require.Nil(t, record, "the work on screen never failed")

	// With nothing on screen the failure belongs to the work at Index.
	poll(snapshot(work("cast", "failed", dead), nil))
	record, err = store.Get(dead)
	require.NoError(t, err)
	require.Equal(t, 1, record.Plays.Fail)
}
