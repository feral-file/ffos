package screenshot

import (
	"context"
	"encoding/binary"
	"fmt"
	"image"
	"image/png"
	"math"
	"net"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// The private socket exposes only a completed, flattened snapshot. No artwork
// buffer or playback command connection crosses this boundary.
const kmsDir = "/run/user/1000/ff-kms"

func kmsOutput(status []byte) (output, error) {
	var w, h, rotation, mhz int
	_, err := fmt.Sscan(string(status), &w, &h, &rotation, &mhz)
	if err != nil || w <= 0 || h <= 0 || w > MaxDimension || h > MaxDimension || w > MaxPixels/h || mhz <= 0 {
		return output{}, ErrUnavailable
	}
	switch rotation {
	case 90, 270:
		w, h = h, w
	case 0, 180:
	default:
		return output{}, ErrUnavailable
	}
	return output{width: w, height: h, kms: true, scale: 1}, nil
}

func captureKMS(ctx context.Context, path string, out output, factor float64) ([]byte, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "unixpacket", path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(CaptureTimeout)
	}
	if err = conn.SetDeadline(deadline); err != nil {
		return nil, err
	}
	var dims [8]byte
	rights := make([]byte, unix.CmsgSpace(4))
	n, count, flags, _, err := conn.(*net.UnixConn).ReadMsgUnix(dims[:], rights)
	if err != nil {
		return nil, err
	}
	messages, err := unix.ParseSocketControlMessage(rights[:count])
	if err != nil || len(messages) != 1 {
		return nil, ErrUnavailable
	}
	fds, err := unix.ParseUnixRights(&messages[0])
	if err != nil {
		return nil, err
	}
	for _, fd := range fds {
		defer func() { _ = unix.Close(fd) }()
	}
	if len(fds) != 1 || n != len(dims) || flags&(unix.MSG_TRUNC|unix.MSG_CTRUNC) != 0 ||
		int(binary.NativeEndian.Uint32(dims[:4])) != out.width || int(binary.NativeEndian.Uint32(dims[4:])) != out.height {
		return nil, ErrUnavailable
	}
	// pread avoids sharing the file position or mapping a truncated file.
	pixels := make([]byte, out.width*out.height*4)
	for pos := 0; pos < len(pixels); {
		size, err := unix.Pread(fds[0], pixels[pos:], int64(pos))
		if err != nil || size == 0 {
			return nil, ErrUnavailable
		}
		pos += size
	}
	return encodeKMS(ctx, pixels, out, factor)
}

func encodeKMS(ctx context.Context, pixels []byte, out output, factor float64) ([]byte, error) {
	w := max(1, int(math.Round(float64(out.width)*factor)))
	h := max(1, int(math.Round(float64(out.height)*factor)))
	if w > MaxDimension || h > MaxDimension || w > MaxPixels/h {
		return nil, ErrInvalidImage
	}
	frame := &image.RGBA{Pix: pixels, Stride: 4 * w, Rect: image.Rect(0, 0, w, h)}
	if w != out.width || h != out.height {
		frame = image.NewRGBA(frame.Rect)
		for y := range h {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			row := ((2*y + 1) * out.height / (2 * h)) * out.width
			for x := range w {
				src := 4 * (row + (2*x+1)*out.width/(2*w))
				copy(frame.Pix[4*(y*w+x):], pixels[src:src+4])
			}
		}
	}
	var data boundedOutput
	encoder := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := encoder.Encode(&data, frame); err != nil {
		return nil, err
	}
	return data.data.Bytes(), ctx.Err()
}

func activeKMS() (output, bool, error) {
	status, err := os.ReadFile(kmsDir + "/output")
	if os.IsNotExist(err) {
		return output{}, false, nil
	}
	if err != nil {
		return output{}, true, err
	}
	screen, err := kmsOutput(status)
	return screen, true, err
}
