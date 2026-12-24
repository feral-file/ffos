package dp1

import (
	"bytes"
	"encoding/json"
	"maps"
	"reflect"
	"strings"

	dp1playlist "github.com/display-protocol/dp1-go/playlist"
)

// Item members the SDK has no field for (a later DP-1 minor's additions, a
// publisher's own) travel beside the typed items and are written back on
// every re-encode, so the player receives what was published (DP-1 §12).
// Item level only: unknown members inside an item's nested objects are still
// dropped, and so are those of items a dynamicQuery or the series catalog
// answered, which arrive here already typed.

var knownItemKeys = jsonFields(reflect.TypeOf(dp1playlist.PlaylistItem{}))

// privateItemKey names the item members this device writes for itself (the
// player trusts ffWorkV1, ffLocalSource, ffCapsuleId; resolvedManifest outranks
// the publisher's inline one). A document never supplies them.
func privateItemKey(k string) bool {
	return strings.HasPrefix(k, "ff") || k == "resolvedManifest"
}

func knownItemKey(k string) bool {
	for known := range knownItemKeys {
		if strings.EqualFold(k, known) {
			return true
		}
	}
	return false
}

// itemExtraKey is an item's typed encoding as narrowing leaves it, so an item
// is found again after filtering, reordering and clearSeriesMarker: the only
// change the pipeline makes to an authored item once it is decoded. A step that
// changes another typed field has to be undone here too.
func itemExtraKey(item dp1playlist.PlaylistItem) (string, error) {
	raw, err := marshalNoEscape(clearSeriesMarker(item))
	return string(raw), err
}

// itemMembers is one item's unknown members.
type itemMembers = map[string]json.RawMessage

// unknownItemMembers pairs raw's items with the typed items decoded from the
// same bytes, position by position. Items equal in every typed field share a
// key, with one entry each in document order, empty ones included. The result
// is nil when no item has unknown members.
func unknownItemMembers(raw json.RawMessage, items []dp1playlist.PlaylistItem) map[string][]itemMembers {
	var members []itemMembers
	if len(items) == 0 || json.Unmarshal(raw, &members) != nil || len(members) != len(items) {
		return nil
	}
	found := false
	for _, item := range members {
		maps.DeleteFunc(item, func(k string, _ json.RawMessage) bool {
			return privateItemKey(k) || knownItemKey(k)
		})
		found = found || len(item) > 0
	}
	if !found {
		return nil
	}
	extras := map[string][]itemMembers{}
	for i, item := range members {
		key, err := itemExtraKey(items[i])
		if err != nil {
			return nil
		}
		extras[key] = append(extras[key], item)
	}
	return extras
}

// sameMembers reports whether every entry holds the same members.
func sameMembers(entries []itemMembers) bool {
	for _, entry := range entries[1:] {
		if !maps.EqualFunc(entries[0], entry, func(a, b json.RawMessage) bool { return bytes.Equal(a, b) }) {
			return false
		}
	}
	return true
}

// spliceItemMembers returns items encoded with their preserved members. Equal
// items take their entries in order. Once some of them were removed, which ones
// are left cannot be told: they get no members rather than another item's,
// unless all of the entries agree.
func spliceItemMembers(items []dp1playlist.PlaylistItem, extras map[string][]itemMembers) (json.RawMessage, error) {
	keys := make([]string, len(items))
	count := map[string]int{}
	for i, item := range items {
		key, err := itemExtraKey(item)
		if err != nil {
			return nil, err
		}
		keys[i] = key
		count[key]++
	}
	out := make([]json.RawMessage, len(items))
	next := map[string]int{}
	for i, item := range items {
		typed, err := marshalNoEscape(item)
		if err != nil {
			return nil, err
		}
		out[i] = typed
		key := keys[i]
		entries, at := extras[key], next[key]
		next[key]++
		if at >= len(entries) || count[key] < len(entries) && !sameMembers(entries) {
			continue
		}
		var members itemMembers
		if err := json.Unmarshal(typed, &members); err != nil {
			return nil, err
		}
		for k, v := range entries[at] {
			if _, taken := members[k]; !taken {
				members[k] = v
			}
		}
		if out[i], err = marshalNoEscape(members); err != nil {
			return nil, err
		}
	}
	return marshalNoEscape(out)
}
