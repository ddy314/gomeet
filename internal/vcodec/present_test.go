package vcodec

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Opt-in only. The native helper opens a real fullscreen GPU surface.
func TestGPUPresenter(t *testing.T) {
	if os.Getenv("GOMEET_PROBE_PRESENT") != "1" {
		t.Skip("requires a display and the native helper beside test binary")
	}
	t.Setenv("GOMEET_GPU_FULLSCREEN", "")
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
	if p.progress.Load() < 3 {
		t.Fatal("missing playback progress")
	}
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
	if newPresenter(t.Context(), "missing-gomeet-test-component") != nil {
		t.Fatal("tried to run an unavailable helper")
	}
}

func TestPresenterStatus(t *testing.T) {
	for _, tc := range []struct {
		status        string
		direct, leave bool
	}{
		{"", false, false}, {"ready software\n", false, false}, {"frame\n", false, false},
		{"ready vulkan\nframe\n", true, false}, {"ready nvdec\nleave\n", true, true},
		{"ready vaapi\nerror\n", true, false}, {"leave\n", false, true},
	} {
		p := new(Presenter)
		timer := time.NewTimer(time.Minute)
		leave := p.readStatus(strings.NewReader(tc.status), timer)
		timer.Stop()
		if leave != tc.leave || p.direct.Load() != tc.direct {
			t.Errorf("unexpected handoff or fullscreen exit for %q", tc.status)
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
	record := binary.LittleEndian.AppendUint64(nil, 1234)
	record = binary.LittleEndian.AppendUint32(record, 1920)
	record = binary.LittleEndian.AppendUint32(record, 1080)
	for _, tc := range []struct {
		data      []byte
		canImport bool
		want      uint64
	}{
		{record[:15], true, 0},
		{make([]byte, 16), true, 0},
		{record, false, 0},
		{bytes.Repeat(record, 2), true, 2},
	} {
		p := &Presenter{surface: func(pid int, handle uint64, w, h int) bool {
			if pid != 42 || handle != 1234 || w != 1920 || h != 1080 {
				t.Fatal("invalid surface passed to renderer")
			}
			return tc.canImport
		}}
		timer := time.NewTimer(time.Minute)
		p.readSurfaces(bytes.NewReader(tc.data), timer, 42)
		timer.Stop()
		if p.progress.Load() != tc.want || p.direct.Load() != (tc.want != 0) {
			t.Fatal("unexpected texture handoff")
		}
	}
}

// Run next to the packaged binaries to catch missing components and
// accidental opt-in gates. This check never opens a display.
func TestInstalledPresenter(t *testing.T) {
	if os.Getenv("GOMEET_CHECK_INSTALL") != "1" {
		t.Skip("run beside an installed viewer")
	}
	open := func() *Presenter {
		if runtime.GOOS == "windows" {
			return NewTexturePresenter(t.Context(), func(int, uint64, int, int) bool { return false })
		}
		return NewPresenter(t.Context())
	}
	p := open()
	if p == nil {
		t.Fatal("packaged viewer unavailable with default settings")
	}
	p.Cancel()
	t.Setenv("GOMEET_VIDEO_DECODER", "software")
	if p = open(); p != nil {
		p.Cancel()
		t.Fatal("ignored forced software decoding")
	}
}
