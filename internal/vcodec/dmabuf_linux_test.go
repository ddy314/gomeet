package vcodec

import (
	"context"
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
	units := sampleUnits(t, "1280x720", 20)
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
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
	for i := range 8 {
		p.Submit(units[i], i == 0)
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
			if pixels[i+1] > 150 {
				bright++
			}
			if pixels[i+1] < 70 {
				dark++
			}
		}
		if bright < 1000 || dark < 1000 {
			t.Fatalf("blank draw, bright=%d dark=%d", bright, dark)
		}
		t.Logf("verified Vulkan image, bright=%d dark=%d", bright, dark)
	default:
		t.Fatal("no exported DMA-BUF")
	}
}
