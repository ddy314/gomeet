package aec

import (
	"math"
	"math/rand/v2"
	"os"
	"slices"
	"testing"
	"time"
)

func TestReferencePeriods(t *testing.T) {
	var ref Reference
	q := newQueue()
	ref.current.Store(q)
	var data [block * 10]float32
	for i := range data {
		data[i] = float32(i)
	}
	ref.Render(data[:127])
	ref.Render(data[127:])
	if len(q.ready) != maxBlocks {
		t.Fatal("unbounded render queue")
	}
	for i := range maxBlocks {
		got := <-q.ready
		if !slices.Equal(got[:], data[block*(4+i):block*(5+i)]) {
			t.Fatal("missing latest 10 ms periods")
		}
	}
	ref.Render(data[:16])
	ref.Reset()
	if ref.current.Load() == q || ref.current.Load().used != 0 {
		t.Fatal("kept previous device samples")
	}
	if n := testing.AllocsPerRun(100, func() { ref.Render(data[:]) }); n != 0 {
		t.Fatalf("render allocations: %g", n)
	}
}

func TestBypass(t *testing.T) {
	t.Setenv("GOMEET_AEC", "0")
	var ref Reference
	mic := [960]float32{1}
	orig := mic
	off := Open(&ref)
	off.Process(&mic)
	off.Close()
	if off != nil || mic != orig {
		t.Fatal("opt-out failed")
	}
	q := newQueue()
	ref.current.Store(q)
	closed := false
	p := &Processor{lib: &api{process: func(_ uintptr, _ *float32, _ int32, _ *float32, out *float32) int32 {
		*out = 2
		return -1
	}, free: func(uintptr) { closed = true }}, handle: 1, q: q, ref: &ref}
	ref.Render(mic[:])
	p.Process(&mic)
	p.Close()
	if !closed || mic != orig || ref.current.Load() != nil {
		t.Fatal("backend failed to bypass cleanly")
	}
}

func TestConcurrentRenderReset(t *testing.T) {
	var ref Reference
	q := newQueue()
	ref.current.Store(q)
	p := &Processor{lib: &api{process: func(uintptr, *float32, int32, *float32, *float32) int32 { return 0 }, create: func() uintptr { return 1 }, free: func(uintptr) {}}, handle: 1, q: q, ref: &ref}
	done := make(chan struct{})
	go func() {
		var samples [300]float32
		for range 4000 {
			ref.Render(samples[:])
		}
		close(done)
	}()
	var mic [960]float32
	for i := range 1500 {
		p.Process(&mic)
		if i%17 == 0 {
			ref.Reset()
		}
	}
	p.Close()
	<-done
}

// A deterministic acoustic path, no user recordings or real device access.
// Run this binary beside the packaged bridge.
func TestNativeEcho(t *testing.T) {
	var ref Reference
	p := Open(&ref)
	if p == nil {
		if os.Getenv("GOMEET_TEST_AEC") == "1" {
			t.Fatal("packaged WebRTC AEC3 missing")
		}
		t.Skip("native WebRTC AEC3 unavailable")
	}
	defer p.Close()
	rng := rand.New(rand.NewPCG(41, 97))
	var far, mic [960]float32
	var line [4800]float32
	var filtered, local float32
	var before, after, nearIn, nearOut float64
	var times []time.Duration
	for i := range 550 {
		if i == 350 {
			ref.Reset()
		}
		for j := range mic {
			k := (i*960 + j) % len(line)
			filtered = .81*filtered + .15*(rng.Float32()-.5)
			far[j] = filtered
			mic[j] = .56*line[(k+4800-2400)%4800] + .15*line[(k+4800-3021)%4800]
			line[k] = filtered
			if i >= 350 {
				far[j] = 0
				local = .78*local + .16*(rng.Float32()-.5)
				mic[j] = local
			}
		}
		ref.Render(far[:480])
		ref.Render(far[480:])
		orig := mic
		start := time.Now()
		p.Process(&mic)
		times = append(times, time.Since(start))
		if p.handle == 0 {
			t.Fatalf("WebRTC failed at frame %d", i)
		}
		for j, x := range mic {
			if math.IsNaN(float64(x)) || math.IsInf(float64(x), 0) {
				t.Fatal("invalid output")
			}
			if i >= 200 && i < 350 {
				before += float64(orig[j] * orig[j])
				after += float64(x * x)
			} else if i >= 400 {
				nearIn += float64(orig[j] * orig[j])
				nearOut += float64(x * x)
			}
		}
	}
	suppression := 10 * math.Log10(before/after)
	gain := 10 * math.Log10(nearOut/nearIn)
	slices.Sort(times)
	t.Logf("50 ms + reflected echo suppression %.1f dB, near-only gain %.1f dB, 20 ms process p50=%v p95=%v p99=%v max=%v", suppression, gain, times[len(times)/2], times[len(times)*95/100], times[len(times)*99/100], times[len(times)-1])
	if !(suppression > 12 && gain > -4 && gain < 3) {
		t.Fatal("expected echo removal with near signal preserved")
	}
}
