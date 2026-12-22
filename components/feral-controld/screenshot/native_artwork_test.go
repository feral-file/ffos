package screenshot

import (
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// layouts answers PresentationLayout from a script: the first read, then the
// second (the last repeats).
type layouts struct {
	reads []Layout
	err   error
	calls int
}

func (l *layouts) PresentationLayout(context.Context) (Layout, error) {
	if l.err != nil {
		return Layout{}, l.err
	}
	got := l.reads[min(l.calls, len(l.reads)-1)]
	l.calls++
	return got, nil
}

var (
	red  = color.RGBA{R: 255, A: 255}
	blue = color.RGBA{B: 255, A: 255}
)

// fakeCompositor puts wlr-randr and grim on PATH. grim checks its scale
// argument and prints a w x h PNG, red inside artwork (in image pixels) and
// blue elsewhere, so a test can see what the crop kept.
func fakeCompositor(t *testing.T, randr, wantScale string, w, h int, artwork image.Rectangle) {
	t.Helper()
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	fixture := filepath.Join(bin, "frame.png")
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if image.Pt(x, y).In(artwork) {
				img.Set(x, y, red)
			} else {
				img.Set(x, y, blue)
			}
		}
	}
	f, err := os.Create(fixture) //nolint:gosec // G304: test-owned temporary path.
	require.NoError(t, err)
	require.NoError(t, png.Encode(f, img))
	require.NoError(t, f.Close())
	scripts := map[string]string{
		"wlr-randr": "#!/bin/sh\necho '" + randr + "'\n",
		"grim":      "#!/bin/sh\n[ \"$4\" = " + wantScale + " ] || exit 1\ncat " + fixture + "\n",
	}
	for name, script := range scripts {
		require.NoError(t, os.WriteFile(filepath.Join(bin, name), []byte(script), 0700)) //nolint:gosec // G306: private executable test fixtures.
	}
}

const hdOutput = `[{"name":"HDMI-A-1","enabled":true,"transform":"normal","scale":1,"modes":[{"width":1920,"height":1080,"current":true}]}]`

func cleanLayout() Layout {
	return Layout{Revision: 7, Age: time.Second, Width: 1920, Height: 1080, Clean: true, Occurrence: "o1",
		Artwork: &Rect{X: 96, Y: 54, Width: 1728, Height: 972}}
}

func nativeWith(l LayoutSource) *Native {
	n := NewNative()
	n.SetLayoutSource(l)
	return n
}

func TestNativeCaptureArtworkCropsToTheStageAndMapsMasks(t *testing.T) {
	// maxEdge 864 halves the 1728-pixel artwork, so the 1920x1080 output is
	// captured at 960x540 with the artwork at (48,27)-(912,513).
	fakeCompositor(t, hdOutput, "0.50000000", 960, 540, image.Rect(48, 27, 912, 513))
	layout := cleanLayout()
	layout.Masks = []Rect{
		{X: 100, Y: 100, Width: 32, Height: 32},  // the pointer, over the artwork
		{X: 0, Y: 0, Width: 40, Height: 40},      // in the margin: not over the artwork
		{X: 0, Y: 1000, Width: 1920, Height: 80}, // the notice band, partly over it
	}
	source := &layouts{reads: []Layout{layout}}
	frame, err := nativeWith(source).CaptureArtwork(t.Context(), 864)
	require.NoError(t, err)
	require.Equal(t, 2, source.calls, "the capture is bracketed by two layout reads")
	require.True(t, frame.Clipped)
	require.Equal(t, "o1", frame.Occurrence, "the frame names the occurrence the player drew")
	require.Equal(t, image.Rect(0, 0, 864, 486), frame.Image.Bounds())
	for _, p := range []image.Point{{0, 0}, {863, 0}, {0, 485}, {863, 485}, {432, 243}} {
		require.Equal(t, red, frame.Image.At(p.X, p.Y), "only artwork pixels are kept, at %v", p)
	}
	require.Equal(t, []image.Rectangle{
		image.Rect(2, 23, 18, 39),    // (100,100)-(132,132) at 0.5, less the crop origin (48,27)
		image.Rect(0, 473, 864, 486), // y 1000..1026 of the artwork at 0.5: 500..513, less 27
	}, frame.Masks)
}

func TestNativeCaptureArtworkRotatedScaledOutput(t *testing.T) {
	// A portrait 1080x1920 output at scale 2: grim's scale is relative to
	// logical pixels, so half size is -s 1.
	rotated := `[{"name":"DP-1","enabled":true,"transform":"90","scale":2,"modes":[{"width":1920,"height":1080,"current":true}]}]`
	fakeCompositor(t, rotated, "1.00000000", 540, 960, image.Rect(0, 0, 540, 960))
	layout := Layout{Revision: 1, Age: time.Second, Width: 1080, Height: 1920, Clean: true, Artwork: &Rect{Width: 1080, Height: 1920}}
	frame, err := nativeWith(&layouts{reads: []Layout{layout}}).CaptureArtwork(t.Context(), 960)
	require.NoError(t, err)
	require.Equal(t, image.Rect(0, 0, 540, 960), frame.Image.Bounds())
}

func TestNativeCaptureArtworkIsNoEvidence(t *testing.T) {
	covered := cleanLayout()
	covered.Clean = false
	young := cleanLayout()
	young.Age = 100 * time.Millisecond
	changed := cleanLayout()
	changed.Revision++
	misfit := cleanLayout()
	misfit.Width, misfit.Height = 3840, 2160
	offscreen := cleanLayout()
	offscreen.Artwork = &Rect{X: 5000, Y: 5000, Width: 10, Height: 10}
	for _, tc := range []struct {
		name   string
		source *layouts
		grimW  int
		want   error
	}{
		{"title card, panel or crossfade", &layouts{reads: []Layout{covered}}, 960, ErrCovered},
		{"no stage rectangle", &layouts{reads: []Layout{{Revision: 1, Age: time.Second, Width: 1920, Height: 1080, Clean: true}}}, 960, ErrCovered},
		{"layout just changed", &layouts{reads: []Layout{young}}, 960, ErrUnavailable},
		{"screen changed during capture", &layouts{reads: []Layout{cleanLayout(), changed}}, 960, ErrUnavailable},
		{"player frame does not fill the output", &layouts{reads: []Layout{misfit}}, 960, ErrUnavailable},
		{"artwork off the output", &layouts{reads: []Layout{offscreen}}, 960, ErrCovered},
		{"layout unreadable", &layouts{err: errors.New("dial")}, 960, ErrUnavailable},
		{"capture of the wrong size", &layouts{reads: []Layout{cleanLayout()}}, 700, ErrInvalidImage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeCompositor(t, hdOutput, "0.50000000", tc.grimW, 540, image.Rect(48, 27, 912, 513))
			frame, err := nativeWith(tc.source).CaptureArtwork(t.Context(), 864)
			require.Nil(t, frame)
			require.ErrorIs(t, err, tc.want)
		})
	}
}

func TestNativeCaptureArtworkSharesTheSingleFlight(t *testing.T) {
	n := nativeWith(&layouts{reads: []Layout{cleanLayout()}})
	n.slot <- struct{}{}
	_, err := n.CaptureArtwork(t.Context(), 864)
	require.ErrorIs(t, err, ErrBusy)
	<-n.slot
	_, err = n.CaptureArtwork(t.Context(), 0)
	require.Error(t, err)
	_, err = n.CaptureArtwork(t.Context(), MaxDimension+1)
	require.Error(t, err)
}
