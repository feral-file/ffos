package mediahealth

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A source the device cannot play is dead on arrival and leaves no record, so
// a later build that can play it is not held back by this one's verdict.
func TestPreflightUnsupportedSourceIsDeadAndNotStored(t *testing.T) {
	store := openTestStore(t, &testClock{})
	const source = "eth://0x1/1"

	results := (&Prober{Store: store}).Preflight(context.Background(), []string{source})

	require.Len(t, results, 1)
	assert.Equal(t, VerdictDead, results[0].Verdict)
	assert.Equal(t, ReasonUnsupportedScheme, results[0].Reason)
	records, err := store.GetMany([]string{source})
	require.NoError(t, err)
	assert.Nil(t, records[source])
	assert.False(t, probeWritesRecord((&Probe{}).ProbeOne(context.Background(), source)))
}

func TestItemHealthUnsupportedSource(t *testing.T) {
	assert.Equal(t, ItemHealth{State: StateBroken, Category: CategoryUnsupported, Reason: ReasonUnsupportedScheme, Layer: LayerL0, Skipped: true}, unsupportedHealth(true))
	assert.Equal(t, UnskippedPlayer, unsupportedHealth(false).Unskipped)
}
