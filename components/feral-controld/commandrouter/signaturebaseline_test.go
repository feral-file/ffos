package commandrouter_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/feral-file/ffos-user/components/feral-controld/commandrouter"
	"github.com/feral-file/ffos-user/components/feral-controld/playerlink"
)

// baselinePlayer presents the restored cast just before it is replaced, the
// latest moment the player can still record it.
type baselinePlayer struct {
	calls    []string
	replaced any
	fail     string
	late     bool
}

func (p *baselinePlayer) Call(_ context.Context, method string, params, result any, _ *playerlink.Preconditions) error {
	p.calls = append(p.calls, method)
	if method == p.fail {
		return errors.New("player unavailable")
	}
	if method == "playback.replace" {
		p.replaced = params
		p.late = true
	}
	if method == "history.list" {
		records := `{"records":[{"recordId":"old"}]}`
		if p.late {
			records = `{"records":[{"recordId":"late"},{"recordId":"old"}]}`
		}
		return json.Unmarshal([]byte(records), result)
	}
	return nil
}

func TestSignatureBaseline(t *testing.T) {
	path := filepath.Join(t.TempDir(), "signature-baseline.json")
	baseline := commandrouter.NewSignatureBaseline(path)
	require.False(t, baseline.Allows("new"), "nothing is established before the baseline")

	require.Error(t, baseline.Record(context.Background(), &baselinePlayer{fail: "boot.set"}))
	require.False(t, baseline.Allows("new"))

	player := &baselinePlayer{}
	require.NoError(t, baseline.Record(context.Background(), player))
	require.Equal(t, []string{"playback.replace", "boot.set", "schedule.set", "history.list"}, player.calls)
	require.Equal(t, map[string]any{"playlist": map[string]any{"items": []any{}}}, player.replaced,
		"a stopped cast could be selected again; an empty one cannot")
	require.False(t, baseline.Allows("old"))
	require.False(t, baseline.Allows("late"), "the restored cast can present until it is replaced")
	require.True(t, baseline.Allows("new"))

	reloaded := commandrouter.NewSignatureBaseline(path)
	again := &baselinePlayer{}
	require.NoError(t, reloaded.Record(context.Background(), again))
	require.Empty(t, again.calls, "the baseline is taken once")
	require.False(t, reloaded.Allows("old"))

	require.NoError(t, commandrouter.ForgetSignatureBaseline(path))
	require.False(t, commandrouter.NewSignatureBaseline(path).Allows("new"))
	var off *commandrouter.SignatureBaseline
	require.True(t, off.Allows("old"))
}
