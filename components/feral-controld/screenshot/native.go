package screenshot

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/draw"
	"math"
	"os/exec"
	"strconv"
	"time"
)

// Native captures the compositor output, including device UI and libmpv. The
// bounded subprocess and separate single-flight lane never occupy player IPC.
// It is evidence of the compositor buffer, not a photograph of panel output.
type Native struct {
	slot   chan struct{}
	layout LayoutSource
}

func NewNative() *Native { return &Native{slot: make(chan struct{}, 1)} }

// Rect is a rectangle in output pixels, origin at the top left.
type Rect struct{ X, Y, Width, Height int }

// Layout is what the player's last submitted frame showed (feral-display's
// presentation.layout). Revision changes whenever the layout does; Age is
// how long the current layout has been on screen.
type Layout struct {
	Revision      uint64
	Age           time.Duration
	Width, Height int
	// Occurrence is the player occurrence the frame drew, "" for none.
	Occurrence string
	Artwork    *Rect
	Clean      bool
	Masks      []Rect
}

// LayoutSource reads the player's current frame layout.
type LayoutSource interface {
	PresentationLayout(ctx context.Context) (Layout, error)
}

// SetLayoutSource enables CaptureArtwork. Call it once, before any capture.
func (n *Native) SetLayoutSource(source LayoutSource) { n.layout = source }

// layoutSettle is how long a layout must have been shown before a capture
// relies on it. The compositor shows a submitted frame a refresh or two later,
// so a layout that just changed may not be on the output yet.
const layoutSettle = 250 * time.Millisecond

type boundedOutput struct{ data bytes.Buffer }

func (b *boundedOutput) Write(p []byte) (int, error) {
	if len(p) > maxScreenshotBytes-b.data.Len() {
		return 0, fmt.Errorf("capture exceeds byte limit")
	}
	return b.data.Write(p)
}

// output is the compositor output the player fills: its name for grim, its
// size in physical pixels as the player sees it (rotation applied) and the
// scale between those pixels and the compositor's logical coordinates.
type output struct {
	kms           bool
	name          string
	width, height int
	scale         float64
}

func (n *Native) acquire() (func(), error) {
	select {
	case n.slot <- struct{}{}:
		return func() { <-n.slot }, nil
	default:
		return nil, ErrBusy
	}
}

func queryOutput(ctx context.Context) (output, error) {
	if screen, active, err := activeKMS(); active {
		return screen, err
	}
	var outputs boundedOutput
	query := exec.CommandContext(ctx, "wlr-randr", "--json")
	query.Stdout = &outputs
	if err := query.Run(); err != nil {
		return output{}, fmt.Errorf("%w: output query: %w", ErrUnavailable, err)
	}
	var screens []struct {
		Name      string  `json:"name"`
		Enabled   bool    `json:"enabled"`
		Transform string  `json:"transform"`
		Scale     float64 `json:"scale"`
		Modes     []struct {
			Width   int  `json:"width"`
			Height  int  `json:"height"`
			Current bool `json:"current"`
		} `json:"modes"`
	}
	if err := json.Unmarshal(outputs.data.Bytes(), &screens); err != nil {
		return output{}, err
	}
	for _, screen := range screens {
		if !screen.Enabled {
			continue
		}
		for _, mode := range screen.Modes {
			if !mode.Current {
				continue
			}
			w, h := mode.Width, mode.Height
			if screen.Transform == "90" || screen.Transform == "270" || screen.Transform == "flipped-90" || screen.Transform == "flipped-270" {
				w, h = h, w
			}
			return output{name: screen.Name, width: w, height: h, scale: screen.Scale}, nil
		}
	}
	return output{}, ErrUnavailable
}

// grab captures the whole output at factor image pixels per output pixel.
func grab(ctx context.Context, out output, factor float64) ([]byte, error) {
	if out.kms {
		data, err := captureKMS(ctx, kmsDir+"/capture.sock", out, factor)
		if err != nil {
			return nil, fmt.Errorf("%w: KMS capture: %w", ErrUnavailable, err)
		}
		return data, nil
	}
	// grim scales logical output coordinates; the mode is in physical pixels.
	if out.scale > 0 {
		factor *= out.scale
	}
	var png boundedOutput
	// No shell: the compositor-owned output name is one argv element, and scale is a bounded computed number.
	capture := exec.CommandContext(ctx, "grim", "-o", out.name, "-s", strconv.FormatFloat(factor, 'f', 8, 64), "-t", "png", "-") //nolint:gosec // G204: compositor output name, no shell or controller-provided command.
	capture.Stdout = &png
	if err := capture.Run(); err != nil {
		return nil, fmt.Errorf("%w: compositor capture: %w", ErrUnavailable, err)
	}
	return png.data.Bytes(), nil
}

func (n *Native) Capture(ctx context.Context, bounds Bounds) (*Image, error) {
	if err := validateBounds(bounds); err != nil {
		return nil, err
	}
	release, err := n.acquire()
	if err != nil {
		return nil, err
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, CaptureTimeout)
	defer cancel()
	out, err := queryOutput(ctx)
	if err != nil {
		return nil, err
	}
	_, _, scale, err := fitDimensions(out.width, out.height, bounds)
	if err != nil {
		return nil, err
	}
	data, err := grab(ctx, out, scale)
	if err != nil {
		return nil, err
	}
	return validatePNG(data, bounds)
}

// CaptureArtwork captures the artwork on the wall for the media-health check:
// the output cropped to the artwork's stage, its longer edge at most maxEdge,
// with the player's pointer and notice band reported as masks.
//
// Only the player knows what it drew, so the capture is bracketed by two
// reads of its frame layout. The first must say the presented work was drawn
// alone and has been for layoutSettle; the second must name the same layout
// revision, or the screen changed while grim read it and the frame is no
// evidence. A frame that is not clean (loading cover, title card, panel,
// crossfade, sleep) is ErrCovered. The native player always reports a stage
// rectangle for a clean frame, so a native capture is always Clipped.
func (n *Native) CaptureArtwork(ctx context.Context, maxEdge int) (*ArtworkFrame, error) {
	if maxEdge <= 0 || maxEdge > MaxDimension {
		return nil, fmt.Errorf("artwork capture edge must be between 1 and %d pixels", MaxDimension)
	}
	if n.layout == nil {
		return nil, fmt.Errorf("%w: the player reports no frame layout", ErrUnavailable)
	}
	release, err := n.acquire()
	if err != nil {
		return nil, err
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, CaptureTimeout)
	defer cancel()

	before, err := n.layout.PresentationLayout(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: frame layout: %w", ErrUnavailable, err)
	}
	if !before.Clean || before.Artwork == nil {
		return nil, ErrCovered
	}
	if before.Age < layoutSettle {
		return nil, fmt.Errorf("%w: the screen changed %s ago", ErrUnavailable, before.Age)
	}
	out, err := queryOutput(ctx)
	if err != nil {
		return nil, err
	}
	// The layout is in the player's drawable pixels. If they are not the
	// output's, the player's window does not fill it and the mapping is unknown.
	if out.width != before.Width || out.height != before.Height {
		return nil, fmt.Errorf("%w: player frame %dx%d does not fill output %dx%d", ErrUnavailable, before.Width, before.Height, out.width, out.height)
	}
	art := intersect(*before.Artwork, Rect{Width: out.width, Height: out.height})
	if art.Width <= 0 || art.Height <= 0 {
		return nil, ErrCovered
	}
	// The output is captured whole at a factor that brings the artwork's
	// longer edge to maxEdge (never upscaled, never over the image budget),
	// then cropped here: grim's region flag takes logical coordinates, which
	// a fractional output scale would round.
	factor := min(1, float64(maxEdge)/float64(max(art.Width, art.Height)))
	_, _, budget, err := fitDimensions(out.width, out.height, Bounds{})
	if err != nil {
		return nil, err
	}
	factor = min(factor, budget)
	data, err := grab(ctx, out, factor)
	if err != nil {
		return nil, err
	}
	after, err := n.layout.PresentationLayout(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: frame layout: %w", ErrUnavailable, err)
	}
	if after.Revision != before.Revision {
		return nil, fmt.Errorf("%w: the screen changed during the capture", ErrUnavailable)
	}
	_, decoded, err := decodeValidPNG(data, Bounds{})
	if err != nil {
		return nil, err
	}
	bounds := decoded.Bounds()
	wantW, wantH := float64(out.width)*factor, float64(out.height)*factor
	if math.Abs(float64(bounds.Dx())-wantW) > 1 || math.Abs(float64(bounds.Dy())-wantH) > 1 {
		return nil, fmt.Errorf("%w: capture is %dx%d, expected about %.0fx%.0f", ErrInvalidImage, bounds.Dx(), bounds.Dy(), wantW, wantH)
	}
	sx := float64(bounds.Dx()) / float64(out.width)
	sy := float64(bounds.Dy()) / float64(out.height)
	// The artwork is rounded inward so no background pixel is judged; masks
	// are rounded outward so no edge of the UI is left in.
	crop := image.Rect(
		int(math.Ceil(float64(art.X)*sx)), int(math.Ceil(float64(art.Y)*sy)),
		int(math.Floor(float64(art.X+art.Width)*sx)), int(math.Floor(float64(art.Y+art.Height)*sy)),
	).Add(bounds.Min).Intersect(bounds)
	if crop.Empty() {
		return nil, fmt.Errorf("%w: the artwork is smaller than a captured pixel", ErrUnavailable)
	}
	frame := image.NewRGBA(image.Rect(0, 0, crop.Dx(), crop.Dy()))
	draw.Draw(frame, frame.Bounds(), decoded, crop.Min, draw.Src)
	var masks []image.Rectangle
	for _, m := range before.Masks {
		m = intersect(m, art)
		if m.Width <= 0 || m.Height <= 0 {
			continue
		}
		r := image.Rect(
			int(math.Floor(float64(m.X)*sx)), int(math.Floor(float64(m.Y)*sy)),
			int(math.Ceil(float64(m.X+m.Width)*sx)), int(math.Ceil(float64(m.Y+m.Height)*sy)),
		).Add(bounds.Min).Sub(crop.Min).Intersect(frame.Bounds())
		if !r.Empty() {
			masks = append(masks, r)
		}
	}
	return &ArtworkFrame{Image: frame, Masks: masks, Clipped: true, Occurrence: before.Occurrence, CapturedAt: time.Now().UTC()}, nil
}

func intersect(a, b Rect) Rect {
	x0, y0 := max(a.X, b.X), max(a.Y, b.Y)
	x1, y1 := min(a.X+a.Width, b.X+b.Width), min(a.Y+a.Height, b.Y+b.Height)
	if x1 <= x0 || y1 <= y0 {
		return Rect{}
	}
	return Rect{X: x0, Y: y0, Width: x1 - x0, Height: y1 - y0}
}
