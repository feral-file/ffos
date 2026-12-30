package contentpath

import "strings"

// Playability is what this device can do with an item's source, as the player
// receives it: after dp1 has rewritten the schemes the device reads itself.
type Playability string

const (
	// PlayResolved: the player loads the source as written.
	PlayResolved Playability = "resolved"
	// PlayHeld: the device reads the work by its address and holds it.
	PlayHeld Playability = "held"
	// PlayUnsupported: a source DP-1 may allow that this device cannot play.
	// The item is skipped and reported; the playlist still plays.
	PlayUnsupported Playability = "unsupported"
)

// localArtworks is the folder of artworks installed on the device
// (ff::local_artworks in feral-display).
const localArtworks = "/home/feralfile/artworks/"

// resolvedPrefixes is the registry of sources the player loads as written.
// feral-display keeps the same list (ff::loadable_source), because it must
// never mount anything else; testdata/source_playability.json pins the two.
// Matching is by exact spelling, as the player does it.
var resolvedPrefixes = []string{"https://", "http://", "data:", "ipfs://", "onchfs://"}

// SourcePlayability classifies one item source, by its address alone. For an
// installed artwork the player also asks for a media type
// (ff::native_media), which a DP-1 item does not carry: one it cannot decode
// is skipped by the player and reads here as resolved.
func SourcePlayability(source string) Playability {
	if _, ipfs := IPFSLocalSource(source); ipfs || IsDeviceLocalSource(source) {
		return PlayHeld
	}
	for _, prefix := range resolvedPrefixes {
		if strings.HasPrefix(source, prefix) {
			return PlayResolved
		}
	}
	if name, ok := strings.CutPrefix(strings.TrimPrefix(source, "file://"), localArtworks); ok && name != "" {
		return PlayResolved
	}
	return PlayUnsupported
}
