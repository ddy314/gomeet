package vcodec

import (
	"context"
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
func readNV12(r io.Reader, decoder string, emit func(*NV12)) error {
	return readAVI(r, "NV12", func(width, height int, pix []byte) {
		end := width * height
		emit(&NV12{Width: width, Height: height, Y: pix[:end:end], UV: pix[end:], Decoder: decoder})
	})
}
