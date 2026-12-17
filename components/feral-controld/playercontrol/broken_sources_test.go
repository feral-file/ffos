package playercontrol

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/feral-file/ffos-user/components/feral-controld/commands"
	"github.com/feral-file/ffos-user/components/feral-controld/playerlink"
)

type brokenCall struct {
	method  string
	sources []string
	fence   *playerlink.Preconditions
}

// brokenPlayer records the calls of one player instance.
type brokenPlayer struct {
	instance string
	err      error
	calls    []brokenCall
}

func (p *brokenPlayer) Snapshot(context.Context) (playerlink.Snapshot, error) {
	return playerlink.Snapshot{Instance: p.instance, Generation: 4, Revision: 5, Host: "responsive"}, nil
}

func (p *brokenPlayer) Call(_ context.Context, method string, params, _ any, fence *playerlink.Preconditions) error {
	call := brokenCall{method: method, fence: fence}
	if method == "brokenSources.set" {
		call.sources = params.(map[string]any)["sources"].([]string)
		p.calls = append(p.calls, call)
		return p.err
	}
	p.calls = append(p.calls, call)
	return nil
}

func newBroken(p Player, current *[]string) *BrokenSources {
	return &BrokenSources{Player: p, Current: func() []string { return *current }, Logger: zap.NewNop()}
}

func TestBrokenSourcesReachThePlayerBeforeThePlaylist(t *testing.T) {
	p := &brokenPlayer{instance: "a"}
	current := []string{"https://o/dead"}
	n := &Native{Player: p, Broken: newBroken(p, &current)}
	_, err := n.Send(t.Context(), cast())
	require.NoError(t, err)
	require.Len(t, p.calls, 2)
	require.Equal(t, "brokenSources.set", p.calls[0].method)
	require.Equal(t, current, p.calls[0].sources)
	require.Equal(t, "a", p.calls[0].fence.Instance)
	require.Equal(t, "brokenSources.v1", p.calls[0].fence.RequiredCapability)
	require.Equal(t, "playback.replace", p.calls[1].method)

	_, err = n.Send(t.Context(), cast())
	require.NoError(t, err)
	require.Len(t, p.calls, 3, "an unchanged set is not sent again")

	// A player that refuses the set still gets the playlist.
	p.err, current = errors.New("lost"), []string{"https://o/other"}
	_, err = n.Send(t.Context(), cast())
	require.NoError(t, err)
	require.Equal(t, "playback.replace", p.calls[len(p.calls)-1].method)
}

func TestBrokenSourcesFollowVerdictsAndPlayerInstances(t *testing.T) {
	p := &brokenPlayer{instance: "a"}
	var current []string
	b := newBroken(p, &current)
	b.Refresh(t.Context())
	require.Len(t, p.calls, 1)
	require.Equal(t, []string{}, p.calls[0].sources, "a player may hold the set of an earlier controld")

	current = []string{"https://o/dead"}
	b.Refresh(t.Context())
	b.Refresh(t.Context())
	require.Len(t, p.calls, 2)

	p.instance = "b" // the player restarted and forgot it
	b.Refresh(t.Context())
	require.Len(t, p.calls, 3)
	require.Equal(t, []string{"https://o/dead"}, p.calls[2].sources)

	current = nil // healed
	b.Refresh(t.Context())
	require.Len(t, p.calls, 4)
	require.Equal(t, []string{}, p.calls[3].sources)
}

func TestBrokenSourcesSendFailures(t *testing.T) {
	for _, tc := range []struct {
		name      string
		err       error
		wantCalls int
	}{
		{"a player without the capability is asked once", &playerlink.RemoteError{Code: "unsupported"}, 1},
		{"a set too large for a frame is not retried", playerlink.ErrRequestTooLarge, 1},
		{"a lost connection is retried", errors.New("broken pipe"), 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &brokenPlayer{instance: "a", err: tc.err}
			current := []string{"https://o/dead"}
			b := newBroken(p, &current)
			b.Refresh(t.Context())
			b.Refresh(t.Context())
			require.Len(t, p.calls, tc.wantCalls)
			p.instance = "b" // updated player
			b.Refresh(t.Context())
			require.Len(t, p.calls, tc.wantCalls+1)
		})
	}
	// Once the capability is known to be missing, a changed set is not sent.
	p := &brokenPlayer{instance: "a", err: &playerlink.RemoteError{Code: "unsupported"}}
	current := []string{"https://o/dead"}
	b := newBroken(p, &current)
	b.Refresh(t.Context())
	current = []string{"https://o/other"}
	b.Refresh(t.Context())
	require.Len(t, p.calls, 1)
}

// The player refuses the whole set over one source longer than its limit.
func TestBrokenSourcesLeaveOutASourceTooLongForTheSet(t *testing.T) {
	p := &brokenPlayer{instance: "a"}
	longest := "data:," + strings.Repeat("x", brokenSourceMaxBytes-len("data:,"))
	current := []string{longest, longest + "x", "https://o/dead"}
	newBroken(p, &current).Refresh(t.Context())
	require.Len(t, p.calls, 1)
	require.Equal(t, []string{longest, "https://o/dead"}, p.calls[0].sources)
}

func TestBrokenSourcesWarnOncePerOutage(t *testing.T) {
	core, logs := observer.New(zap.WarnLevel)
	p := &brokenPlayer{instance: "a", err: errors.New("broken pipe")}
	current := []string{"https://o/dead"}
	b := newBroken(p, &current)
	b.Logger = zap.New(core)
	for range 3 {
		b.Refresh(t.Context())
	}
	require.Equal(t, 1, logs.Len())
	p.err = nil
	b.Refresh(t.Context())
	p.err, current = errors.New("broken pipe"), nil
	b.Refresh(t.Context())
	require.Equal(t, 2, logs.Len(), "a new outage is reported again")
}

// The real player with the real client: no mock on either side of the socket.
func TestBrokenSourcesAgainstTheRealPlayer(t *testing.T) {
	binary := os.Getenv("FF_NATIVE_CORE")
	if binary == "" {
		t.Skip("set FF_NATIVE_CORE to compiled ff-player-core for cross-language test")
	}
	directory, err := os.MkdirTemp("", "ff-broken-") // short: a socket path has a length limit
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	socket := filepath.Join(directory, "player.sock")
	start := func() (stop func()) {
		command := exec.Command(binary, filepath.Join(directory, "state.sqlite"), socket) //nolint:gosec // G204: explicit test executable supplied by the build, no shell or network input.
		require.NoError(t, command.Start())
		return func() { _ = command.Process.Kill(); _ = command.Wait() }
	}
	client := playerlink.New(socket)
	t.Cleanup(func() { _ = client.Close() })
	snapshot := func() (state playerlink.Snapshot) {
		require.Eventually(t, func() bool {
			state, err = client.Snapshot(t.Context())
			return err == nil
		}, 10*time.Second, 20*time.Millisecond)
		return state
	}
	stop := start()
	t.Cleanup(func() { stop() })
	snapshot()

	const dead, alive, gone = "https://example.org/dead", "https://example.org/alive", "https://example.org/gone"
	current := []string{dead, gone}
	broken := newBroken(client, &current)
	n := &Native{Player: client, Broken: broken}
	command := commands.Command{Type: commands.CMD_DISPLAY_PLAYLIST, Arguments: map[string]any{"dp1_call": map[string]any{"items": []any{
		map[string]any{"source": dead}, map[string]any{"source": alive}, map[string]any{"source": gone}}}}}
	_, err = n.Send(t.Context(), command)
	require.NoError(t, err)
	state := snapshot()
	require.Equal(t, 1, state.Selected.Index, "the broken first work is never mounted")
	require.Equal(t, []int{0, 2}, state.SkippedIndices)
	require.NotNil(t, state.PlayOutcomes)

	// The player restarts: it skips nothing until the set is sent again.
	before := state.Instance
	stop()
	stop = start()
	require.Eventually(t, func() bool { return snapshot().Instance != before }, 10*time.Second, 20*time.Millisecond)
	state = snapshot()
	require.NotNil(t, state.SkippedIndices)
	require.Empty(t, state.SkippedIndices)
	broken.Refresh(t.Context())
	require.Equal(t, []int{0, 2}, snapshot().SkippedIndices)

	// A healed source plays again.
	current = []string{gone}
	broken.Refresh(t.Context())
	require.Equal(t, []int{2}, snapshot().SkippedIndices)
	_, err = n.Send(t.Context(), command)
	require.NoError(t, err)
	require.Equal(t, 0, snapshot().Selected.Index)
}
