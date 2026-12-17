package mediahealth

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	dp1playlist "github.com/display-protocol/dp1-go/playlist"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestService(t *testing.T, f Fetcher, clock *testClock) *Service {
	t.Helper()
	p := newPassProber(t, f, clock)
	return New(Config{Store: p.Store, Prober: p, Now: clock.Now, Online: func() bool { return true }})
}

func items(sources ...string) []dp1playlist.PlaylistItem {
	out := make([]dp1playlist.PlaylistItem, len(sources))
	for i, s := range sources {
		out[i] = dp1playlist.PlaylistItem{ID: s, Title: "t" + s, Source: s}
	}
	return out
}

func TestService_OutcomesDrainIntoTheStore(t *testing.T) {
	clock := &testClock{t: time.Now()}
	s := newTestService(t, newTableFetcher(), clock)
	defer func() { _ = s.Close() }()

	list := items("https://o/a", "https://o/b")
	s.ObservePlayback(list, 0, nil, &Outcomes{CastSeq: 1, Entries: []Outcome{
		{Seq: 1, Source: "https://o/a", Kind: OutcomeFail, Stage: StageDecode, Code: "image"},
		{Seq: 2, Source: "https://o/b", Kind: OutcomeOK, Stage: StageReady, MediaType: "image"},
	}})
	s.ObservePlayback(list, 0, nil, &Outcomes{CastSeq: 1, Entries: []Outcome{
		{Seq: 1, Source: "https://o/a", Kind: OutcomeFail, Stage: StageDecode, Code: "image"},
		{Seq: 2, Source: "https://o/b", Kind: OutcomeOK, Stage: StageReady, MediaType: "image"},
		{Seq: 3, Source: "https://o/a", Kind: OutcomeFail, Stage: StageDecode, Code: "image"},
	}})
	health := s.ItemHealths(list, nil)
	require.Len(t, health, 2)
	assert.Equal(t, StateBroken, health[0].State)
	assert.Equal(t, CategoryRenderFailed, health[0].Category)
	assert.Equal(t, StateOK, health[1].State)

	assert.Equal(t, []string{"https://o/a"}, s.BrokenSources())

	rows, err := s.Report(list, nil)
	require.NoError(t, err)
	assert.Equal(t, 2, rows[0].Plays.Fail)
	assert.Equal(t, "thttps://o/a", rows[0].Title)
}

func TestService_OfflineFailuresAreNotCounted(t *testing.T) {
	clock := &testClock{t: time.Now()}
	p := newPassProber(t, newTableFetcher(), clock)
	online := false
	s := New(Config{Store: p.Store, Prober: p, Now: clock.Now, Online: func() bool { return online }})
	defer func() { _ = s.Close() }()
	list := items("https://o/a")
	s.ObservePlayback(list, 0, nil, &Outcomes{CastSeq: 1, Entries: []Outcome{
		{Seq: 1, Source: "https://o/a", Kind: OutcomeFail, Stage: StageDecode},
		{Seq: 2, Source: "https://o/a", Kind: OutcomeFail, Stage: StageDecode},
	}})
	rec, err := s.Store().Get("https://o/a")
	require.NoError(t, err)
	assert.Empty(t, rec.State, "two failures, both offline: no verdict")
	assert.Equal(t, 0, rec.Plays.Fail)

	online = true
	// Two DISTINCT plays (another source between them) once online.
	s.ObservePlayback(list, 0, nil, &Outcomes{CastSeq: 2, Entries: []Outcome{
		{Seq: 3, Source: "https://o/a", Kind: OutcomeFail, Stage: StageDecode},
		{Seq: 4, Source: "https://o/other", Kind: OutcomeOK, Stage: StageReady, MediaType: "image"},
		{Seq: 5, Source: "https://o/a", Kind: OutcomeFail, Stage: StageDecode},
	}})
	rec, err = s.Store().Get("https://o/a")
	require.NoError(t, err)
	assert.Equal(t, StateBroken, rec.State, "the same two failures online conclude")

	unknown := New(Config{Store: p.Store, Prober: p, Now: clock.Now})
	unknown.ObservePlayback(items("https://o/b"), 0, nil, &Outcomes{CastSeq: 1, Entries: []Outcome{
		{Seq: 1, Source: "https://o/b", Kind: OutcomeFail, Stage: StageDecode},
		{Seq: 2, Source: "https://o/x", Kind: OutcomeOK, Stage: StageReady, MediaType: "image"},
		{Seq: 3, Source: "https://o/b", Kind: OutcomeFail, Stage: StageDecode},
	}})
	rec, err = p.Store.Get("https://o/b")
	require.NoError(t, err)
	assert.Empty(t, rec.State, "no connectivity verdict wired reads as offline")
}

func TestService_PreflightAndReset(t *testing.T) {
	clock := &testClock{t: time.Now()}
	f := newTableFetcher()
	f.answers["https://o/a"] = ok(404, "", nil, -1)
	s := newTestService(t, f, clock)
	res := s.Preflight(context.Background(), []string{"https://o/a"})
	assert.Equal(t, VerdictDead, res[0].Verdict)
	path := s.Store().Path()
	require.NoError(t, s.Reset())
	_, err := os.Stat(filepath.Dir(path))
	assert.True(t, os.IsNotExist(err), "factory reset removes the store directory")
}

// An onchfs work the device has not read from chain yet fails in the
// player for want of bytes. Those failures, and the ready of its error
// page, must leave no record: nothing could heal a verdict on a
// device-held source (feral-file/ffos-user#427).
func TestService_OnchfsOutcomesAreNotRecorded(t *testing.T) {
	clock := &testClock{t: time.Now()}
	s := newTestService(t, newTableFetcher(), clock)
	defer func() { _ = s.Close() }()

	src := "https://cy46rsmjzxosyd46sunre2rbwglegcmfjqfi4cu3cgj2mvogoeva.onchfs.invalid/?fxhash=0x06ec"
	list := items(src, "https://o/b")
	play := func(seq int64) []Outcome {
		return []Outcome{
			{Seq: seq, Source: src, Kind: OutcomeFail, Stage: StageOther},
			{Seq: seq + 1, Source: src, Kind: OutcomeFail, Stage: StageDetect, Code: "404"},
			{Seq: seq + 2, Source: src, Kind: OutcomeFail, Stage: StageDecode},
			{Seq: seq + 3, Source: "https://o/b", Kind: OutcomeOK, Stage: StageReady, MediaType: "image"},
		}
	}
	entries := append(play(1), play(5)...)
	entries = append(entries, Outcome{Seq: 9, Source: src, Kind: OutcomeOK, Stage: StageReady, MediaType: "iframe"})
	s.ObservePlayback(list, 0, nil, &Outcomes{CastSeq: 1, Entries: entries})

	rec, err := s.Store().Get(src)
	require.NoError(t, err)
	assert.Nil(t, rec, "two failed plays and a ready of an onchfs work write nothing")
	assert.Empty(t, s.BrokenSources())
}

// The set the player skips survives a controld restart, and a source leaves
// it when it heals or its verdict expires. A skipped source still comes due,
// so the recheck that heals it is made although it never plays.
func TestService_BrokenSourcesFollowTheStore(t *testing.T) {
	clock := &testClock{t: time.Now()}
	path := filepath.Join(t.TempDir(), "store.db")
	open := func() *Service {
		store, err := Open(path, Options{Now: clock.Now})
		require.NoError(t, err)
		return New(Config{Store: store, Now: clock.Now})
	}
	dead := ProbeResult{Verdict: VerdictDead, Status: 404, Reason: ReasonHTTPStatus}
	s := open()
	for _, src := range []string{"https://o/b", "https://o/a"} {
		_, err := s.Store().ApplyProbe(src, dead)
		require.NoError(t, err)
	}
	require.NoError(t, s.Close())
	s = open()
	defer func() { _ = s.Close() }()
	assert.Equal(t, []string{"https://o/a", "https://o/b"}, s.BrokenSources())

	clock.Advance(RecheckBroken + time.Second)
	assert.Empty(t, s.BrokenSources(), "an expired verdict skips nothing")
	due, err := s.Store().Due(clock.Now(), 10, nil)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"https://o/a", "https://o/b"}, due)

	_, err = s.Store().ApplyProbe("https://o/a", dead)
	require.NoError(t, err)
	_, err = s.Store().ApplyProbe("https://o/b", ProbeResult{Verdict: VerdictAlive, Status: 200})
	require.NoError(t, err)
	assert.Equal(t, []string{"https://o/a"}, s.BrokenSources())
}
