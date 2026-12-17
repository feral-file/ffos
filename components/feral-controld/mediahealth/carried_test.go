package mediahealth

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A large data: source is the work itself. It must leave no record, whoever
// reports on it, and the lookahead must not judge it again and again for want
// of one (feral-file/feral-file#3587).
func TestCarriedWorkIsNeverRecorded(t *testing.T) {
	clock := &testClock{t: time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)}
	s := openTestStore(t, clock)
	small := "data:text/html,<p>hi</p>"
	carried := "data:text/html," + strings.Repeat("x", 20<<10)
	malformed := "data:" + strings.Repeat("x", 20<<10)

	prober := &Prober{Probe: &Probe{}, Store: s, Now: clock.Now}
	results := prober.Preflight(context.Background(), []string{small, carried, malformed})
	assert.Equal(t, VerdictInline, results[1].Verdict, "a cast still judges the payload")
	_, err := s.ApplyOutcome(Outcome{Source: carried, Kind: OutcomeFail, Stage: StageDecode}, true)
	require.NoError(t, err)

	count, err := s.Count()
	require.NoError(t, err)
	assert.Equal(t, 1, count, "only the small source has a record")

	l := &Lookahead{Prober: prober, Store: s, Now: clock.Now}
	l.Observe([]string{carried, malformed}, 0)
	assert.False(t, l.step(context.Background(), nil), "a carried work is never due")
}
