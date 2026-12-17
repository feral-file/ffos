package main

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/feral-file/ffos-user/components/feral-controld/mediahealth"
	"github.com/feral-file/ffos-user/components/feral-controld/playerlink"
	"github.com/feral-file/ffos-user/components/feral-controld/status"
)

const healthyWork, deadWork = "https://healthy.example/w", "https://dead.example/w"

// wall polls a player whose finished plays are given in the player's own wire
// form, through the same decoding, mapping and hook as the status poller.
type wall struct {
	t       *testing.T
	path    string
	svc     *mediahealth.Service
	observe func(*status.PlayerStatus)
}

func newWall(t *testing.T) *wall {
	w := &wall{t: t, path: filepath.Join(t.TempDir(), "health.db")}
	w.start()
	t.Cleanup(func() { _ = w.svc.Close() })
	return w
}

func (w *wall) start() {
	store, err := mediahealth.Open(w.path, mediahealth.Options{})
	require.NoError(w.t, err)
	w.svc = mediahealth.New(mediahealth.Config{Store: store, Online: func() bool { return true }})
	w.observe = observeMediaHealth(w.svc)
}

// poll shows healthyWork with deadWork requested and failed, the state in which
// a failure inferred from the status is charged to the wrong work.
func (w *wall) poll(playOutcomes string) *status.PlayerStatus {
	w.t.Helper()
	work := func(id, stage, source string) *playerlink.Occurrence {
		return &playerlink.Occurrence{ID: id, Generation: 1, Stage: stage, NavigationCommitted: true, Context: "personal", Item: json.RawMessage(`{"id":"a","source":"` + source + `"}`),
			Display: playerlink.Display{Scaling: "fit", Margin: json.RawMessage(`0`), Background: "#000000"}}
	}
	list := func(source string) json.RawMessage {
		return json.RawMessage(`{"dpVersion":"1.0.0","id":"p","title":"t","items":[{"id":"a","source":"` + source + `"}]}`)
	}
	snapshot := playerlink.Snapshot{Instance: "host", Generation: 1, Revision: 1, Host: "responsive", Loop: "playlist", Context: "personal",
		Playlist: list(deadWork), PresentedPlaylist: list(healthyWork), Settings: playerlink.Settings{Framing: "artwork", Tombstone: "timed"},
		Selected: work("cast", "failed", deadWork), Presented: work("shown", "presented", healthyWork), Recovery: &playerlink.RecoveryStatus{Exhausted: true}}
	require.NoError(w.t, json.Unmarshal([]byte(`{"playOutcomes":`+playOutcomes+`}`), &snapshot))
	st, err := status.NativePlayerStatus(snapshot)
	require.NoError(w.t, err)
	require.Equal(w.t, 3, *st.RenderStatus, "controllers still see the failed cast")
	w.observe(st)
	return st
}

func (w *wall) plays(source string) mediahealth.PlayStats {
	w.t.Helper()
	record, err := w.svc.Store().Get(source)
	require.NoError(w.t, err)
	if record == nil {
		return mediahealth.PlayStats{}
	}
	return record.Plays
}

// deadPlay is one exhausted work; each `at` is a different moment.
func deadPlay(seq, at int) string {
	return fmt.Sprintf(`{"seq":%d,"atMs":%d,"source":%q,"ok":false,"stage":"detect","code":"404"}`, seq, time.Now().UnixMilli()-100000+int64(at), deadWork)
}

func TestObserveMediaHealth_AFailureIsChargedToItsOwnWorkOnce(t *testing.T) {
	w := newWall(t)
	first := deadPlay(1, 1)
	for range 5 {
		w.poll("[" + first + "]")
	}
	require.Equal(t, 1, w.plays(deadWork).Fail, "one bad mount counts once")
	require.Empty(t, w.svc.BrokenSources(), "one bad mount hides nothing")
	w.poll("[" + first + "," + deadPlay(2, 2) + "]")
	require.Equal(t, []string{deadWork}, w.svc.BrokenSources())
	require.Zero(t, w.plays(healthyWork), "the work on screen never failed")
}

func TestObserveMediaHealth_RestartsCountNothingTwice(t *testing.T) {
	w := newWall(t)
	first := deadPlay(1, 1)
	w.poll("[" + first + "]")

	// controld restarts under the same player, which shows the same list.
	require.NoError(t, w.svc.Close())
	w.start()
	w.poll("[" + first + "]")
	require.Equal(t, 1, w.plays(deadWork).Fail)
	require.Empty(t, w.svc.BrokenSources())

	// The player restarts: an empty list, then numbering from one again.
	mediaHealthCursorReconciler(w.svc)(t.Context())
	w.poll("[]")
	require.Equal(t, 1, w.plays(deadWork).Fail)
	w.poll("[" + deadPlay(1, 2) + "]")
	require.Equal(t, []string{deadWork}, w.svc.BrokenSources(), "a failure after the restart is a play of its own")
}

func TestObserveMediaHealth_SuccessesAndDeviceFailures(t *testing.T) {
	now := time.Now().UnixMilli()
	play := func(seq int, rest string) string {
		return fmt.Sprintf(`{"seq":%d,"atMs":%d,"source":%q,%s}`, seq, now-1000+int64(seq), deadWork, rest)
	}
	const refused, device = `"ok":false,"stage":"detect","code":"403"`, `"ok":false,"stage":"other"`
	for _, tc := range []struct {
		name         string
		second       string
		wantState    mediahealth.State
		wantFailures int
	}{
		{"a web page presents between", `"ok":true`, "", 2},
		{"a decoded image proves the work", `"ok":true,"mediaType":"image"`, mediahealth.StateOK, 2},
		{"a device failure between", device, mediahealth.StateBroken, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWall(t)
			w.poll("[" + play(1, refused) + "," + play(2, tc.second) + "," + play(3, refused) + "]")
			record, err := w.svc.Store().Get(deadWork)
			require.NoError(t, err)
			require.Equal(t, tc.wantState, record.State)
			require.Equal(t, tc.wantFailures, record.Plays.Fail)
		})
	}
	w := newWall(t)
	w.poll("[" + play(1, device) + "," + play(2, device) + "," + play(3, device) + "]")
	require.Zero(t, w.plays(deadWork).Fail)
	require.Empty(t, w.svc.BrokenSources())
}

// A player that reports no plays is judged by the probe alone.
func TestObserveMediaHealth_APlayerWithoutTheListLeavesNoPlayEvidence(t *testing.T) {
	w := newWall(t)
	for range 3 {
		require.Nil(t, w.poll("null").Outcomes)
	}
	require.NotNil(t, w.poll("[]").Outcomes)
	for _, source := range []string{healthyWork, deadWork} {
		record, err := w.svc.Store().Get(source)
		require.NoError(t, err)
		require.Nil(t, record)
	}
}
