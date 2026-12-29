package capture

import (
	"context"
	"errors"
	"image"
	"runtime"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/screencapture"
)

func TestWindowsSources(t *testing.T) {
	displays := []mygo.Display{{ID: 123, Primary: true}, {ID: 456}}
	windows := []screencapture.Window{{ID: 1<<45 + 123, App: "Editor", Title: "计划\n文档"}}
	got := windowsSources(displays, windows)
	want := []Source{
		{Name: "屏幕 1（主屏幕）", ID: 123},
		{Name: "屏幕 2", ID: 456},
		{Name: "Editor · 计划 文档", ID: windows[0].ID, Window: true},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("sources = %+v, want %+v", got, want)
	}
	for _, s := range got {
		if n := s.native(); n.ID() != s.ID || n.IsWindow() != s.Window {
			t.Fatalf("native source for %+v = %v", s, n)
		}
	}
}

func TestLinuxPortalChoices(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux desktop portal")
	}
	got, err := Sources(t.Context())
	if err != nil || len(got) != 2 || got[0].native().IsWindow() || !got[1].native().IsWindow() || got[0].ID != 0 || got[1].ID != 0 {
		t.Fatalf("portal choices = %+v, err = %v", got, err)
	}
}

func TestCanceledBeforeStart(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Sources(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Sources = %v", err)
	}
	if err := Stream(ctx, Source{}, 60, func(*image.RGBA) { t.Fatal("unexpected frame") }); !errors.Is(err, context.Canceled) {
		t.Fatalf("Stream = %v", err)
	}
}

func TestLatestFrameAndStaticScreen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		frames := make(chan screencapture.Frame, 2)
		first := image.NewRGBA(image.Rect(0, 0, 4, 4))
		resized := image.NewRGBA(image.Rect(0, 0, 6, 8))
		frames <- screencapture.Frame{Image: first}
		start := time.Now()
		var got []*image.RGBA
		sample(ctx, frames, nil, 60, func(img *image.RGBA) {
			got = append(got, img)
			switch len(got) {
			case 1:
				if !time.Now().Equal(start) {
					t.Fatal("first frame delayed")
				}
				frames <- screencapture.Frame{Image: new(image.RGBA)}
				frames <- screencapture.Frame{Image: resized}
			case 3:
				cancel()
			}
		})
		if !slices.Equal(got, []*image.RGBA{first, resized, resized}) || time.Since(start) != time.Second/60+200*time.Millisecond {
			t.Fatalf("frames = %v, elapsed = %v", got, time.Since(start))
		}
	})
}

func TestCancelBeforeFirstFrame(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		time.AfterFunc(time.Second, cancel)
		sample(ctx, make(chan screencapture.Frame), nil, 60, func(*image.RGBA) {
			t.Fatal("unexpected frame")
		})
		if !errors.Is(ctx.Err(), context.Canceled) {
			t.Fatal("returned before cancellation")
		}
	})
}

func TestSlowEncoderSkipsBacklog(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		frames := make(chan screencapture.Frame, 2)
		done := make(chan struct{})
		frames <- screencapture.Frame{Image: new(image.RGBA)}
		latest := new(image.RGBA)
		count := 0
		sample(t.Context(), frames, done, 60, func(img *image.RGBA) {
			count++
			if count == 1 {
				frames <- screencapture.Frame{Image: new(image.RGBA)}
				frames <- screencapture.Frame{Image: latest}
				time.Sleep(100 * time.Millisecond)
				return
			}
			if img != latest {
				t.Fatal("stale frame after encoder stall")
			}
			close(done)
		})
		if count != 2 {
			t.Fatalf("frames = %d, want 2", count)
		}
	})
}

func TestSystemStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		frames := make(chan screencapture.Frame, 1)
		done := make(chan struct{})
		frames <- screencapture.Frame{Image: new(image.RGBA)}
		start := time.Now()
		time.AfterFunc(250*time.Millisecond, func() {
			close(frames)
			close(done)
		})
		count := 0
		sample(t.Context(), frames, done, 60, func(*image.RGBA) { count++ })
		if count != 2 || time.Since(start) != 250*time.Millisecond {
			t.Fatalf("frames = %d, elapsed = %v", count, time.Since(start))
		}
	})
}
