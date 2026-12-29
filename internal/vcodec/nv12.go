package vcodec

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"io"
	"os"
	"runtime"
	"strings"
	"sync"
)

// NV12 is an immutable, tightly packed video frame. The renderer consumes
// both planes directly. Only callers of YCbCr need planar chroma.
type NV12 struct {
	Width, Height int
	Y, UV         []byte
	Decoder       string
	once          sync.Once
	planar        *image.YCbCr
}

func (f *NV12) YCbCr() *image.YCbCr {
	f.once.Do(func() {
		cb, cr := make([]byte, len(f.UV)/2), make([]byte, len(f.UV)/2)
		for i := range cb {
			cb[i], cr[i] = f.UV[2*i], f.UV[2*i+1]
		}
		f.planar = &image.YCbCr{Y: f.Y, Cb: cb, Cr: cr, YStride: f.Width, CStride: f.Width / 2,
			SubsampleRatio: image.YCbCrSubsampleRatio420, Rect: image.Rect(0, 0, f.Width, f.Height)}
	})
	return f.planar
}

func decoderOrder() []string {
	var order []string
	switch choice := strings.ToLower(strings.TrimSpace(os.Getenv("GOMEET_VIDEO_DECODER"))); choice {
	case "cuda", "vaapi", "d3d11va":
		order = append(order, choice)
	case "", "auto":
		switch runtime.GOOS {
		case "windows":
			order = append(order, "d3d11va")
		case "linux":
			if _, err := os.Stat("/dev/nvidiactl"); err == nil {
				order = append(order, "cuda")
			}
			if _, err := os.Stat("/dev/dri/renderD128"); err == nil {
				order = append(order, "vaapi")
			}
		}
	}
	return append(order, "software")
}

// DecodeVideo keeps the native 4:2:0 layout all the way to the UI. Fall
// back to the older image encoders for stripped-down FFmpeg builds.
func DecodeVideo(ctx context.Context, input <-chan []byte, emit func(*NV12), planar func(*image.YCbCr), rgba func(*image.RGBA)) error {
	return decodeStream(ctx, input, append(decoderOrder(), "pgmyuv", "pam"), func(mode string, r io.Reader, ready func()) error {
		switch mode {
		case "pgmyuv":
			return readYUV(r, func(f *image.YCbCr) { ready(); planar(f) })
		case "pam":
			return readFrames(r, func(f *image.RGBA) { ready(); rgba(f) })
		default:
			return readNV12(r, mode, func(f *NV12) { ready(); emit(f) })
		}
	})
}

// Raw NV12 has no geometry. FFmpeg's single-stream non-seekable AVI
// supplies it once per SPS and prefixes each frame with its byte count.
// Accept only that narrow layout. Never allocate from a chunk length.
func readNV12(r io.Reader, decoder string, emit func(*NV12)) error {
	in := bufio.NewReaderSize(r, 64<<10)
	var h [12]byte
	if _, err := io.ReadFull(in, h[:]); err != nil {
		return err
	}
	if string(h[:4]) != "RIFF" || string(h[8:]) != "AVI " {
		return errors.New("invalid video container")
	}
	var width, height int
	for remaining := 1 << 20; ; {
		if _, err := io.ReadFull(in, h[:8]); err != nil {
			return err
		}
		n := binary.LittleEndian.Uint32(h[4:])
		remaining -= 8
		if string(h[:4]) == "LIST" {
			if _, err := io.ReadFull(in, h[8:]); err != nil {
				return err
			}
			if string(h[8:]) == "movi" {
				break
			}
			remaining -= 4
			if n < 4 {
				return errors.New("invalid AVI list")
			}
			if string(h[8:]) == "hdrl" || string(h[8:]) == "strl" {
				n = 0
			} else {
				n -= 4
			}
		}
		if n > 1<<20 || int(n) > remaining {
			return errors.New("oversized video header")
		}
		if string(h[:4]) == "strf" {
			if n < 40 {
				return errors.New("short video format")
			}
			b, err := in.Peek(40)
			if err != nil {
				return err
			}
			width, height = int(binary.LittleEndian.Uint32(b[4:])), int(binary.LittleEndian.Uint32(b[8:]))
			if string(b[16:20]) != "NV12" {
				return errors.New("expected NV12 video")
			}
		}
		size := int(n + n%2)
		remaining -= size
		if _, err := in.Discard(size); err != nil {
			return err
		}
	}
	if width < 2 || width > maxWidth || width%2 != 0 || height < 2 || height > maxHeight || height%2 != 0 {
		return fmt.Errorf("invalid NV12 dimensions %d x %d", width, height)
	}
	end := width * height
	for {
		if _, err := io.ReadFull(in, h[:8]); err == io.EOF {
			return nil
		} else if err != nil {
			return err
		}
		if string(h[:4]) != "00dc" && string(h[:4]) != "00db" {
			return errors.New("unexpected video chunk")
		}
		n := binary.LittleEndian.Uint32(h[4:])
		if n == 0 {
			continue
		} // AVI timestamp padding
		if n != uint32(end+end/2) {
			return errors.New("invalid NV12 frame size")
		}
		pix := make([]byte, int(n))
		if _, err := io.ReadFull(in, pix); err != nil {
			return err
		}
		emit(&NV12{Width: width, Height: height, Y: pix[:end:end], UV: pix[end:], Decoder: decoder})
	}
}
