package dp1

import (
	"encoding/json"
	"regexp"
	"strconv"
)

// DP-1 core §4: a margin is a number of pixels or a px, %, vw or vh string,
// and unknown units are rejected. The schema says so for every playlist field
// it describes; `override` is free-form there, so its margin is checked here.
// The owner's own display settings are not playlist fields and are not judged.
var marginPattern = regexp.MustCompile(`^\d+(\.\d+)?(px|%|vw|vh)$`)

// badOverrideMargin reports an item whose override.display.margin is a string
// in a unit DP-1 does not have. Exact member names, as the player reads them.
func badOverrideMargin(override json.RawMessage) bool {
	var members map[string]json.RawMessage
	if json.Unmarshal(override, &members) != nil {
		return false
	}
	var display map[string]json.RawMessage
	if json.Unmarshal(members["display"], &display) != nil {
		return false
	}
	var margin string
	return json.Unmarshal(display["margin"], &margin) == nil && !marginPattern.MatchString(margin)
}

// overrideMarginPointers names the items badOverrideMargin refuses.
func overrideMarginPointers(items json.RawMessage) []string {
	var list []map[string]json.RawMessage
	if json.Unmarshal(items, &list) != nil {
		return nil
	}
	var pointers []string
	for i, item := range list {
		if badOverrideMargin(item["override"]) {
			pointers = append(pointers, "/items/"+strconv.Itoa(i)+"/override/display/margin")
		}
	}
	return pointers
}
