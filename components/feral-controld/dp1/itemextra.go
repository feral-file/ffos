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

// itemExtraKey groups items across the pipeline's copying, filtering and
// reordering. Items have no required id, so the source is part of it.
func itemExtraKey(item dp1playlist.PlaylistItem) string {
	return item.ID + "\x00" + item.Source
}

// ItemMembers is one item's unknown members, with the item's typed encoding to
// tell it from another item of the same id and source.
type ItemMembers struct {
	typed   string
	members map[string]json.RawMessage
}

// unknownItemMembers pairs raw's items with the typed items decoded from the
// same bytes, position by position. A key is kept when any of its items has
// unknown members, with an entry for every one of its items.
func unknownItemMembers(raw json.RawMessage, items []dp1playlist.PlaylistItem) map[string][]ItemMembers {
	var members []map[string]json.RawMessage
	if len(items) == 0 || json.Unmarshal(raw, &members) != nil || len(members) != len(items) {
		return nil
	}
	found := map[string]bool{}
	for i, item := range members {
		maps.DeleteFunc(item, func(k string, _ json.RawMessage) bool {
			return privateItemKey(k) || knownItemKey(k)
		})
		if len(item) > 0 {
			found[itemExtraKey(items[i])] = true
		}
	}
	if len(found) == 0 {
		return nil
	}
	extras := map[string][]ItemMembers{}
	for i, item := range members {
		key := itemExtraKey(items[i])
		if !found[key] {
			continue
		}
		typed, err := marshalNoEscape(items[i])
		if err != nil {
			return nil
		}
		extras[key] = append(extras[key], ItemMembers{typed: string(typed), members: item})
	}
	return extras
}

// takeItemMembers picks the entry for one encoded item: the unused one with the
// same typed encoding, else (the pipeline changed a field) the first unused one.
func takeItemMembers(entries []ItemMembers, used []bool, typed string) map[string]json.RawMessage {
	pick := -1
	for i := range entries {
		if used[i] {
			continue
		}
		if entries[i].typed == typed {
			pick = i
			break
		}
		if pick < 0 {
			pick = i
		}
	}
	if pick < 0 {
		return nil
	}
	used[pick] = true
	return entries[pick].members
}

// spliceItemMembers returns items encoded with their preserved members.
func spliceItemMembers(items []dp1playlist.PlaylistItem, extras map[string][]ItemMembers) (json.RawMessage, error) {
	out := make([]json.RawMessage, len(items))
	used := map[string][]bool{}
	for i, item := range items {
		typed, err := marshalNoEscape(item)
		if err != nil {
			return nil, err
		}
		key := itemExtraKey(item)
		if entries := extras[key]; entries != nil {
			if used[key] == nil {
				used[key] = make([]bool, len(entries))
			}
			extra := takeItemMembers(entries, used[key], string(typed))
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
