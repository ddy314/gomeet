package vcodec

import (
	"context"
	"testing"
	"time"
)

func TestPresenterBackpressure(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p := &Presenter{ctx: ctx, cancel: cancel, units: make(chan []byte, 1)}
	if p.Submit([]byte{1}, false) || len(p.units) != 0 {
		t.Fatal("sent dependent frame at startup")
	}
	if p.Submit([]byte{2}, true) || len(p.units) != 1 {
		t.Fatal("abandoned window before GPU was ready")
	}
	p.direct.Store(true)
	if p.Submit([]byte{3}, false) || ctx.Err() == nil {
		t.Fatal("slow presenter blocked recovery")
	}
}

func TestPresenterKeyframeReplacesBacklog(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p := &Presenter{ctx: ctx, cancel: cancel, units: make(chan []byte, 6)}
	for n := range 5 {
		p.Submit([]byte{byte(n)}, n == 0)
	}
	p.Submit([]byte{9, 8}, true)
	if len(p.units) != 1 || p.queued.Load() != 2 || (<-p.units)[0] != 9 {
		t.Fatal("obsolete GOP retained")
	}
}

func TestPresenterAutomaticSelection(t *testing.T) {
	for _, key := range []string{"GOMEET_GPU_FULLSCREEN", "GOMEET_MYGO_D3D11"} {
		for _, tc := range []struct {
			setting, decoder string
			want             bool
		}{
			{"", "", true}, {"auto", "Auto", true}, {"1", "", true}, {"0", "", false},
			{"off", "", false}, {"1", " Software ", false}, {"", "d3d11va", false},
		} {
			t.Setenv(key, tc.setting)
			t.Setenv("GOMEET_VIDEO_DECODER", tc.decoder)
			if autoPresent(key) != tc.want {
				t.Errorf("%s=%q decoder=%q, want automatic=%v", key, tc.setting, tc.decoder, tc.want)
			}
		}
	}
}

func TestPresenterStalledOutput(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p := &Presenter{ctx: ctx, cancel: cancel, units: make(chan []byte, 4)}
	p.direct.Store(true)
	p.waitingSince = time.Now().Add(-time.Minute)
	if !p.Submit([]byte{1}, true) {
		t.Fatal("a long idle period ended playback")
	}
	p.waitingSince = time.Now().Add(-time.Minute)
	p.progress.Add(1)
	if !p.Submit([]byte{2}, false) {
		t.Fatal("discarded responsive viewer")
	}
	p.waitingSince = time.Now().Add(-time.Minute)
	if p.Submit([]byte{3}, false) || ctx.Err() == nil {
		t.Fatal("stalled viewer still owns input")
	}
}

func TestPresenterTextureHandoff(t *testing.T) {
	for _, accept := range []bool{false, true} {
		p := &Presenter{ctx: t.Context(), surface: func(*Surface) bool { return accept }}
		if p.publish(&Surface{Width: maxWidth + 1, Height: 720}) || p.direct.Load() {
			t.Fatal("accepted oversized texture")
		}
		if p.publish(&Surface{Width: 1920, Height: 1080}) != accept || p.direct.Load() != accept {
			t.Fatal("unexpected texture handoff")
		}
	}
}
func TestSurfaceLifetime(t *testing.T) {
	freed := 0
	f := &Surface{mapping: 1, release: func(uintptr) { freed++ }}
	f.Hold()
	f.Hold()
	f.Release()
	if freed != 0 {
		t.Fatal("recycled while renderer was reading")
	}
	f.Release()
	if freed != 1 {
		t.Fatal("mapping leaked")
	}
}
