package screenshot

import (
	"bytes"
	"context"
	"image/png"
	"testing"
)

func TestKMSOutput(t *testing.T) {
	for _, s := range []string{"", "3840 2160 45 60000", "0 2160 0 60000", "4096 4096 0 60000", "3840 2160 0 0"} {
		if _, err := kmsOutput([]byte(s)); err == nil {
			t.Errorf("accepted invalid mode %q", s)
		}
	}
	out, err := kmsOutput([]byte("3840 2160 270 59940\n"))
	if err != nil || !out.kms || out.width != 2160 || out.height != 3840 {
		t.Fatalf("portrait output %+v %v", out, err)
	}
}

func TestKMSSnapshot(t *testing.T) {
	out, err := kmsOutput([]byte("2 2 0 60000"))
	if err != nil {
		t.Fatal(err)
	}
	pixels := []byte{255, 0, 0, 255, 0, 255, 0, 255, 0, 0, 255, 255, 255, 255, 255, 255}
	for _, scale := range []float64{1, 0.5} {
		data, err := encodeKMS(context.Background(), pixels, out, scale)
		if err != nil {
			t.Fatal(err)
		}
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil || img.Bounds().Dx() != int(2*scale) {
			t.Fatalf("invalid snapshot %v", err)
		}
		if scale == 1 {
			for i := range 4 {
				r, g, b, a := img.At(i%2, i/2).RGBA()
				if r>>8 != uint32(pixels[i*4]) || g>>8 != uint32(pixels[i*4+1]) || b>>8 != uint32(pixels[i*4+2]) || a != 65535 {
					t.Fatalf("wrong corner %d", i)
				}
			}
		}
	}
}
