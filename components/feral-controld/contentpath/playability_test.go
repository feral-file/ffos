package contentpath

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The vectors are read by feral-display's core tests too: it keeps the list of
// what it may mount, and the two must answer alike.
func TestSourcePlayability(t *testing.T) {
	raw, err := os.ReadFile("testdata/source_playability.json")
	require.NoError(t, err)
	var vectors []struct {
		Source      string      `json:"source"`
		Playability Playability `json:"playability"`
	}
	require.NoError(t, json.Unmarshal(raw, &vectors))
	require.NotEmpty(t, vectors)
	for _, v := range vectors {
		assert.Equal(t, v.Playability, SourcePlayability(v.Source), v.Source)
	}
}

func TestSourcePlayabilityHoldsDeviceLocalSources(t *testing.T) {
	a, ok := ParseArweave("ar://KCkhmQYXjfNYh3h7QVw8BF5g4U__nmI0HHwNYlx3Bq0")
	require.True(t, ok)
	assert.Equal(t, PlayHeld, SourcePlayability(a.SourceURL()))
}
