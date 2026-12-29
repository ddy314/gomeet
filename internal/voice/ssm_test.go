package voice

import (
	"encoding/json"
	"math"
	"math/rand/v2"
	"os"
	"slices"
	"testing"
	"time"
)

func TestSSMEnrollment(t *testing.T) {
	p := testProfile(t)
	if p.Embedding == [128]float32{} || p.Embedding != p.encodeSpeaker() {
		t.Fatal("enrollment did not cache encoder output")
	}
	old := *p
	clear(old.Embedding[:])
	s := NewModel(&old, false, true)
	withCache := NewModel(p, false, true)
	if *s.ssm.film != *withCache.ssm.film || *s.ssm.film == [2048]float32{} {
		t.Fatal("v2 enrollment with no cached embedding must produce identical conditioning")
	}
	raw, _ := json.Marshal(old)
	var recovered Profile
	if err := json.Unmarshal(append(raw[:len(raw)-1], []byte(`,"ssm1":[null]}`)...), &recovered); err != nil || !recovered.Valid() || recovered != old {
		t.Fatal("malformed cache discarded a usable profile")
	}
	old.Version = 1
	clear(old.Templates[:])
	if !s.SetProfile(&old) || *s.ssm.film == [2048]float32{} {
		t.Fatal("v1 mean-only enrollment lost")
	}
	if !s.SetProfile(nil) || *s.ssm.film != [2048]float32{} {
		t.Fatal("personal conditioning leaked into generic mode")
	}
}

func TestSSMCausality(t *testing.T) {
	p := testProfile(t)
	a, b := NewModel(p, false, true), NewModel(p, false, true)
	x := testFrame(10)
	y := x
	clear(y[hop:])
	a.Apply(&x)
	b.Apply(&y)
	if !slices.Equal(x[:hop], y[:hop]) || a.ssm.state == b.ssm.state {
		t.Fatal("recurrent model has future dependence or no temporal state")
	}
	prev := a.spec
	a.SelectModel(false, false)
	if a.ssm != nil || a.spec != prev {
		t.Fatal("SSM -> VoiceMask lost the pending output")
	}
	a.SelectModel(true, false)
	if a.ssm == nil || a.spec != prev {
		t.Fatal("VoiceMask -> SSM lost the pending output")
	}
	var tail [2 * hop]float32
	a.Apply(&tail)
	if tail == [2 * hop]float32{} {
		t.Fatal("lost overlap while switching")
	}
}

func TestSSMTimeoutResync(t *testing.T) {
	// Deliberately stall a simulated device. The in-flight request is
	// isolated from CPU mutations and cannot overwrite any later result.
	p := testProfile(t)
	a, b := NewModel(p, false, true), NewModel(p, false, true)
	g := &ssmWorker{in: make(chan ssmRequest, 1), out: make(chan ssmResult, 1), stop: make(chan struct{}), dirty: true}
	a.ssm.worker = g
	defer a.Close()
	for i := range 12 {
		x := testFrame(i)
		y := x
		before := b.ssm.state
		a.Apply(&x)
		b.Apply(&y)
		if x != y || a.ssm.state != b.ssm.state || a.hops != b.hops {
			t.Fatalf("frame %d state advanced twice or samples changed", i)
		}
		if i == 0 {
			if !g.pending || a.Stats().Timeouts != 1 {
				t.Fatal("deadline not observed")
			}
			req := <-g.in
			if req.state != before || req.film == nil {
				t.Fatal("first request missing checkpoint")
			}
			g.out <- ssmResult{state: [1024]float32{999}}
		} else if i == 11 {
			if len(g.in) != 1 || !g.pending {
				t.Fatal("worker failed to drain late result and retry")
			}
			req := <-g.in
			if req.state != before || req.film == nil || *req.film != *b.ssm.film {
				t.Fatal("did not resume from latest CPU state")
			}
		}
	}
	if got := a.Stats(); got != (FrameStats{Frames: 12, Timeouts: 2}) {
		t.Fatal(got)
	}
}

// Start and stop the optional GPU mid-stream, change the target while
// processing, and compare the actual waveform to continuous CPU inference.
func TestSSMDeviceContinuity(t *testing.T) {
	if os.Getenv("GOMEET_TEST_OPENCL") != "1" {
		t.Skip("opt in to GPU test")
	}
	p := testProfile(t)
	a, b := NewModel(p, false, true), NewModel(p, true, true)
	defer b.Close()
	rng := rand.New(rand.NewPCG(14, 9))
	var peak float64
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for i := range 200 {
		<-tick.C
		switch i {
		case 60:
			a.SetProfile(nil)
			b.SetProfile(nil)
		case 90:
			b.SetGPU(false)
		case 100:
			a.SetProfile(p)
			b.SetProfile(p)
		case 110:
			b.SetGPU(true)
		}
		x := testFrame(i)
		for k := range x {
			x[k] += .02 * float32(rng.NormFloat64())
		}
		y := x
		a.Apply(&x)
		b.Apply(&y)
		for k := range x {
			peak = max(peak, math.Abs(float64(x[k]-y[k])))
		}
	}
	t.Logf("actual PCM peak difference %g, %+v", peak, b.Stats())
	if !(peak < 1e-5) || b.Stats().GPU == 0 || b.Stats().Frames != 200 {
		t.Fatal("no GPU or discontinuity")
	}
}

func BenchmarkSSM(b *testing.B) {
	s := NewModel(testProfile(b), false, true)
	x := testFrame(4)
	s.Apply(&x)
	b.ReportAllocs()
	for b.Loop() {
		frame := x
		s.Apply(&frame)
	}
}
