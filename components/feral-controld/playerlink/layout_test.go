package playerlink

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPresentationLayoutIsAQuery(t *testing.T) {
	layout := map[string]any{
		"revision": 4, "ageMs": 900, "width": 1920, "height": 1080, "occurrence": "o1", "clean": true,
		"artwork": map[string]any{"x": 96, "y": 54, "width": 1728, "height": 972},
		"masks":   []any{map[string]any{"x": 10, "y": 20, "width": 32, "height": 32}},
	}
	host := &fakeHost{version: 2, snapshots: []map[string]any{baseSnapshot()}, layout: layout,
		hello: map[string]any{"capabilities": []any{"presentation.layout.v1"}}}
	got, err := connect(t, host).PresentationLayout(testContext(t))
	require.NoError(t, err)
	require.Equal(t, uint64(4), got.Revision)
	require.True(t, got.Clean)
	require.Equal(t, &LayoutRect{X: 96, Y: 54, Width: 1728, Height: 972}, got.Artwork)
	require.Equal(t, []LayoutRect{{X: 10, Y: 20, Width: 32, Height: 32}}, got.Masks)
	host.mu.Lock()
	defer host.mu.Unlock()
	require.False(t, host.layoutKeyed, "a query carries no instance, generation or key")
}

func TestPresentationLayoutNeedsTheCapability(t *testing.T) {
	host := &fakeHost{version: 2, snapshots: []map[string]any{baseSnapshot()}, layout: map[string]any{"revision": 1, "width": 1, "height": 1}}
	_, err := connect(t, host).PresentationLayout(testContext(t))
	var remote *RemoteError
	require.ErrorAs(t, err, &remote)
	require.Equal(t, "unsupported", remote.Code)
	require.Zero(t, host.count("presentation.layout"), "an older host is never asked")
}

func TestPresentationLayoutBeforeAnyFrame(t *testing.T) {
	host := &fakeHost{version: 2, snapshots: []map[string]any{baseSnapshot()},
		layout: map[string]any{"revision": 0, "ageMs": 0, "width": 0, "height": 0, "clean": false, "masks": []any{}},
		hello:  map[string]any{"capabilities": []any{"presentation.layout.v1"}}}
	_, err := connect(t, host).PresentationLayout(testContext(t))
	require.Error(t, err)
}
