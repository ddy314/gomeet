package vcodec

import (
	"context"
	"image"
	"os"
	"runtime"
	"testing"
	"time"
)

func TestControlMergesRequests(t *testing.T) {
	c := new(Control)
	if c.Apply(Update{Key: true}) {
		t.Fatal("inactive control")
	}
	updates, stop := ListenControl(WithControl(t.Context(), c))
	c.Apply(Update{Bitrate: 900000, Key: true})
	c.Apply(Update{Bitrate: 600000})
	if u := <-updates; !u.Key || u.Bitrate != 600000 {
		t.Fatal(u)
	}
	stop()
	if c.Apply(Update{Key: true}) {
		t.Fatal("stale encoder control")
	}
}

// Run from dist. Both encoder and decoder have to work with an empty PATH.
func TestInstalledMedia(t *testing.T) {
	if os.Getenv("GOMEET_CHECK_INSTALL") != "1" {
		t.Skip("run beside native libraries")
	}
	t.Setenv("PATH", t.TempDir())
	if nativeMedia() == nil {
		t.Fatal("missing native codec")
	}
	if runtime.GOOS == "windows" && textures() == nil {
		t.Fatal("missing texture DLL")
	}
	for _, enc := range []string{"openh264", "auto"} {
		t.Run(enc, func(t *testing.T) {
			t.Setenv("GOMEET_VIDEO_DECODER", "software")
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			ctrl := new(Control)
			in := make(chan *image.RGBA, 1)
			out := make(chan []byte, 8)
			done := make(chan error, 1)
			go func() {
				done <- Encode(WithControl(ctx, ctrl), Options{Width: 1280, Height: 720, FPS: 30, Bitrate: 1800000, Encoder: enc}, in, func(unit []byte) { out <- unit })
			}()
			var units [][]byte
			pull := func(key bool) {
				t.Helper()
				select {
				case unit := <-out:
					if key && !independentUnit(unit) {
						t.Fatalf("missing IDR at frame %d", len(units))
					}
					units = append(units, unit)
				case err := <-done:
					t.Fatalf("encoder ended: %v", err)
				case <-ctx.Done():
					t.Fatal("stalled encoder")
				}
			}
			in <- redImage(1280, 720)
			pull(true)
			if !ctrl.Apply(Update{Bitrate: 950000, Key: true}) {
				t.Fatal("no live encoder")
			}
			pull(true)
			in <- redImage(640, 480)
			pull(true)
			close(in)
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			b := make(chan []byte, 3)
			for _, u := range units {
				b <- u
			}
			close(b)
			got := 0
			err := DecodeVideo(ctx, b, func(f *NV12) {
				defer f.Release()
				if got >= 3 || f.Height != 720 || f.Width != []int{1280, 1280, 960}[got] || f.UV[1] < 170 {
					t.Fatalf("frame %d %dx%d red chroma %d", got, f.Width, f.Height, f.UV[1])
				}
				got++
			}, nil, nil)
			if got != 3 || err != nil {
				t.Fatalf("%d/3 decoded: %v", got, err)
			}
		})
	}
}
