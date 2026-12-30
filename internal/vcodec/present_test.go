package vcodec

import (
	"context"
	"os"
	"testing"
	"time"
)

// Opt-in only. The native helper opens a real fullscreen GPU surface.
func TestGPUPresenter(t *testing.T) {
	if os.Getenv("GOMEET_PROBE_PRESENT") != "1" {
		t.Skip("requires a display and the native helper beside test binary")
	}
	t.Setenv("GOMEET_GPU_FULLSCREEN", "1")
	units := sampleUnits(t, "1920x1080", 60)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p := NewPresenter(ctx)
	if p == nil {
		t.Fatal("presenter unavailable")
	}
	exited := make(chan bool, 1)
	go func() { exited <- p.Run() }()
	start := time.Now()
	tick := time.NewTicker(time.Second / 60)
	defer tick.Stop()
	direct := 0
	for i := range 240 {
		select {
		case <-tick.C:
		case <-exited:
			t.Fatalf("presenter exited at frame %d", i)
		}
		if i%30 == 0 {
			t.Logf("frame %d pending %d", i, len(p.units))
		}
		if p.Submit(units[i%60], i%60 == 0) {
			if direct == 0 {
				t.Logf("GPU handoff after %s", time.Since(start))
			}
			direct++
		}
	}
	if len(p.units) > 8 {
		t.Errorf("decoder behind by %d frames", len(p.units))
	}
	cancel()
	select {
	case user := <-exited:
		if user {
			t.Fatal("cancel treated as user exit")
		}
	case <-time.After(time.Second):
		t.Fatal("presenter stalled on shutdown")
	}
	t.Logf("routed %d of 240 units directly", direct)
	if direct < 120 {
		t.Fatal("GPU handoff too late")
	}
}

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
