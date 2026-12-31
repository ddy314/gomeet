package vcodec

import (
	"context"
	"image"
	"image/draw"
	"os"
	"testing"
	"time"

	"github.com/egoist/mygo/gomeetbridge"
)

func TestNativeDMABUF(t *testing.T) {
	if os.Getenv("GOMEET_TEST_DMABUF") != "1" {
		t.Skip("requires VA-API and Vulkan import")
	}
	if nativeMedia() == nil {
		t.Fatal("native component missing")
	}
	t.Logf("supported modifiers %x", gomeetbridge.Modifiers())
	t.Setenv("PATH", t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	img := image.NewRGBA(image.Rect(0, 0, 1280, 720))
	draw.Draw(img, img.Rect, image.Black, image.Point{}, draw.Src)
	draw.Draw(img, image.Rect(0, 0, 640, 720), image.White, image.Point{}, draw.Src)
	frames := make(chan *image.RGBA, 8)
	for range cap(frames) {
		frames <- img
	}
	close(frames)
	var units [][]byte
	opt := Options{Width: 1280, Height: 720, FPS: 30, Encoder: "openh264"}
	if err := Encode(ctx, opt, frames, func(b []byte) { units = append(units, b) }); err != nil || len(units) == 0 {
		t.Fatalf("native input: %v (%d units)", err, len(units))
	}
	surface := make(chan *Surface, 1)
	p := NewTexturePresenter(ctx, func(s *Surface) bool {
		s.Hold()
		select {
		case surface <- s:
		default:
			s.Release()
		}
		return false
	})
	if p == nil {
		t.Fatal("no presenter")
	}
	done := make(chan struct{})
	go func() { defer close(done); p.Run() }()
	for i, unit := range units {
		p.Submit(unit, i == 0)
	}
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("no driver response")
	}
	select {
	case s := <-surface:
		defer s.Release()
		t.Logf("exported %dx%d modifier %#x", s.Width, s.Height, s.DRM[0])
		pixels, err := gomeetbridge.Probe(s.DRM, s.Width, s.Height, s)
		if err != nil {
			t.Fatal(err)
		}
		var bright, dark int
		for i := 0; i+3 < len(pixels); i += 4 {
			if i/4%1280 < 640 && pixels[i+1] > 210 {
				bright++
			}
			if i/4%1280 >= 640 && pixels[i+1] < 40 {
				dark++
			}
		}
		if bright < 440000 || dark < 440000 {
			t.Fatalf("blank draw, bright=%d dark=%d", bright, dark)
		}
		t.Logf("verified Vulkan image, bright=%d dark=%d", bright, dark)
	default:
		t.Fatal("no exported DMA-BUF")
	}
}
