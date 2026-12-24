package dp1

import (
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

// itemExtraKey identifies an item across the pipeline's copying, filtering
// and reordering. Items have no required id, so the source is part of it.
func itemExtraKey(item dp1playlist.PlaylistItem) string {
	return item.ID + "\x00" + item.Source
}

// unknownItemMembers pairs raw's items with the typed items decoded from the
// same bytes, position by position.
func unknownItemMembers(raw json.RawMessage, items []dp1playlist.PlaylistItem) map[string]map[string]json.RawMessage {
	var members []map[string]json.RawMessage
	if len(items) == 0 || json.Unmarshal(raw, &members) != nil || len(members) != len(items) {
		return nil
	}
	var extras map[string]map[string]json.RawMessage
	for i, item := range members {
		maps.DeleteFunc(item, func(k string, _ json.RawMessage) bool {
			return privateItemKey(k) || knownItemKey(k)
		})
		if len(item) == 0 {
			continue
		}
		if extras == nil {
			extras = map[string]map[string]json.RawMessage{}
		}
		extras[itemExtraKey(items[i])] = item
	}
	return extras
}

// spliceItemMembers returns items encoded with their preserved members.
func spliceItemMembers(items []dp1playlist.PlaylistItem, extras map[string]map[string]json.RawMessage) (json.RawMessage, error) {
	out := make([]json.RawMessage, len(items))
	for i, item := range items {
		typed, err := marshalNoEscape(item)
		if err != nil {
			return nil, err
		}
		if extra := extras[itemExtraKey(item)]; extra != nil {
			var members map[string]json.RawMessage
			if err := json.Unmarshal(typed, &members); err != nil {
				return nil, err
			}
			for k, v := range extra {
				if _, taken := members[k]; !taken {
					members[k] = v
				}
			}
			if typed, err = marshalNoEscape(members); err != nil {
				return nil, err
			}
		}
		out[i] = typed
	}
	return marshalNoEscape(out)
}
