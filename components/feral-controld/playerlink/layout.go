package playerlink

import (
	"context"
	"errors"
)

// LayoutRect is a rectangle in output pixels, origin at the top left.
type LayoutRect struct {
	X      int `json:"x"`
	Y      int `json:"y"`
	Width  int `json:"width"`
	Height int `json:"height"`
}

// PresentationLayout is what the host's last submitted frame showed
// (presentation.layout). Revision advances only when the layout changes, so
// two reads with the same revision bracket an unchanged screen; AgeMS is how
// long the current layout has been shown.
type PresentationLayout struct {
	Revision   uint64       `json:"revision"`
	AgeMS      int64        `json:"ageMs"`
	Width      int          `json:"width"`
	Height     int          `json:"height"`
	Occurrence *string      `json:"occurrence"`
	Artwork    *LayoutRect  `json:"artwork"`
	Clean      bool         `json:"clean"`
	Masks      []LayoutRect `json:"masks"`
}

// PresentationLayout reads the layout of the host's last submitted frame. It
// is a query: it never changes playback and shares the command lane only for
// one small round trip.
func (c *Client) PresentationLayout(ctx context.Context) (PresentationLayout, error) {
	var layout PresentationLayout
	if err := c.Call(ctx, "presentation.layout", nil, &layout, &Preconditions{RequiredCapability: "presentation.layout.v1"}); err != nil {
		return PresentationLayout{}, err
	}
	if layout.Revision == 0 || layout.Width <= 0 || layout.Height <= 0 {
		return PresentationLayout{}, errors.New("native player has not presented a frame")
	}
	return layout, nil
}
