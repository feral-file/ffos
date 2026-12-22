package playercontrol

import (
	"encoding/json"
	"maps"
	"strings"

	"github.com/feral-file/ffos-user/components/feral-controld/commands"
	"github.com/feral-file/ffos-user/components/feral-controld/mediahealth"
)

// A slot extends the corresponding source, MIME, rating and replay binding
// already on the socket. Don't repeat URLs or manifest data in this projection.
type workPlan struct {
	titleCard
	Duration float64        `json:"duration"`
	Display  map[string]any `json:"display"`
}

type playbackPlan struct {
	Version    int                        `json:"version"`
	Original   *commands.OriginalDocument `json:"original,omitempty"`
	Exhibition string                     `json:"exhibition"`
	QRURL      string                     `json:"qrUrl"`
	Items      []workPlan                 `json:"items"`
}

func authoredDuration(defaults, item map[string]any) float64 {
	override, _ := item["override"].(map[string]any)
	for _, layer := range []map[string]any{item, override, defaults} {
		if seconds, ok := layer["duration"].(float64); ok {
			return seconds
		}
	}
	return 0
}

// Estimate the bound native document, including the private field names.
// Keep legacy casts playable when the projection would cross either cap.
// Stop before expanding a large shared display layer across the whole list.
func attachPlaybackPlan(params, playlist map[string]any, original *commands.OriginalDocument) {
	items, _ := playlist["items"].([]any)
	defaults, _ := playlist["defaults"].(map[string]any)
	cards := resolveTitleCards(playlist)
	if strings.ContainsRune(cards.Exhibition, 0) {
		return
	}
	plan := playbackPlan{Version: 1, Original: original, Exhibition: cards.Exhibition, QRURL: cards.QRURL, Items: make([]workPlan, len(items))}
	header := make(map[string]any, len(playlist))
	for k, v := range playlist {
		if k != "items" {
			header[k] = v
		}
	}
	shared := plan
	shared.Items = nil
	header["ffPlanV1"] = shared
	data, err := json.Marshal(header)
	if err != nil {
		return
	}
	total := len(data) + 16
	for i, raw := range items {
		item, _ := raw.(map[string]any)
		card := cards.Items[i]
		if strings.ContainsRune(card.Title, 0) || strings.ContainsRune(card.Artists, 0) {
			return
		}
		plan.Items[i] = workPlan{card, authoredDuration(defaults, item), authoredDisplay(defaults, item)}
		// The player bounds an item without the work a large data: source
		// carries (feral-file/feral-file#3587); the total still counts it.
		bounded, carried := item, 0
		if source, _ := item["source"].(string); mediahealth.CarriesWork(source) {
			bounded = maps.Clone(item)
			delete(bounded, "source")
			if carried, err = wireSize(source); err != nil {
				return
			}
		}
		body, err := wireSize(bounded)
		if err != nil {
			return
		}
		work, err := json.Marshal(plan.Items[i])
		if err != nil {
			return
		}
		if body+len(work)+16 > 64<<10 {
			return
		}
		total += body + carried + len(work) + 17
		if total > 16<<20 {
			return
		}
	}
	params["playbackPlan"] = plan
}

// wireSize is v's size as playerlink sends it and the player counts it:
// without the HTML escapes json.Marshal adds, which make raw on-chain HTML
// several times larger.
func wireSize(v any) (int, error) {
	var size byteCount
	encoder := json.NewEncoder(&size)
	encoder.SetEscapeHTML(false)
	err := encoder.Encode(v)
	return int(size), err
}

type byteCount int

func (n *byteCount) Write(p []byte) (int, error) {
	*n += byteCount(len(p))
	return len(p), nil
}
