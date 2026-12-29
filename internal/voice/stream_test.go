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

func testFrame(index int) (x [2 * hop]float32) {
	for i := range x {
		t := float64(i+index*len(x)) / 48000
		phase := 2*math.Pi*160*t + 2*math.Sin(25*t)
		x[i] = float32((.06 + .05*math.Sin(11*t)) * (math.Sin(phase) + .65*math.Sin(2*phase) + .3*math.Sin(7*phase)))
	}
	return
}

func testProfile(t testing.TB) *Profile {
	t.Helper()
	var e Enrollment
	rng := rand.New(rand.NewPCG(4, 5))
	for i := range 400 {
		x := testFrame(i)
		for j := range x {
			x[j] += .003 * float32(rng.NormFloat64())
		}
		e.Add(&x)
	}
	p, err := e.Profile()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestEnrollment(t *testing.T) {
	p := testProfile(t)
	data, err := json.Marshal(p)
	if err != nil || len(data) > 10000 {
		t.Fatal("profile serialization", err)
	}
	var back Profile
	if err := json.Unmarshal(data, &back); err != nil || back != *p {
		t.Fatal("profile round trip", err)
	}
	var quiet, steady, clipped Enrollment
	for range 400 {
		var x [2 * hop]float32
		quiet.Add(&x)
		for i := range x {
			x[i] = float32(.2 * math.Sin(2*math.Pi*200*float64(i)/48000))
		}
		steady.Add(&x)
		for i := range x {
			x[i] = 1
		}
		clipped.Add(&x)
	}
	for _, e := range []*Enrollment{&quiet, &steady, &clipped} {
		if p, err := e.Profile(); err == nil || p != nil {
			t.Fatal("unusable enrollment accepted")
		}
	}
	p.Shape[10] = float32(math.NaN())
	if New(nil, false) == nil || New(p, true) != nil {
		t.Fatal("invalid profile started a worker")
	}
}

func TestWindowDelay(t *testing.T) {
	var spec spectrum
	var want [hop]float32
	var ones [64]float32
	for i := range ones {
		ones[i] = 1
	}
	r := rand.New(rand.NewPCG(3, 4))
	for range 50 {
		var bins [size]complex64
		var x [hop]float32
		for i := range x {
			x[i] = r.Float32() - .5
		}
		ref := x
		spec.analyze(x[:], &bins)
		spec.synthesize(x[:], &bins, &ones)
		for i, v := range x {
			if math.Abs(float64(v-want[i])) > 1e-6 {
				t.Fatal("overlap reconstruction", i, v, want[i])
			}
		}
		want = ref
	}
}

func TestConditionedStream(t *testing.T) {
	p := testProfile(t)
	a := New(p, false)
	slices.Reverse(p.Shape[:])
	b := New(p, false)
	var diff float64
	for f := range 50 {
		x := testFrame(f)
		if f == 0 {
			x[500] = float32(math.NaN())
			x[600] = float32(math.Inf(1))
		}
		y := x
		a.Apply(&x)
		b.Apply(&y)
		for i, v := range x {
			if !(v >= -1 && v <= 1) {
				t.Fatal("invalid PCM")
			}
			diff += math.Abs(float64(v - y[i]))
		}
	}
	if !(diff > 1) {
		t.Fatal("model ignored enrollment", diff)
	}
}

func TestWorkerPastDeadline(t *testing.T) {
	g := &gpuWorker{input: make(chan gpuRequest, 1), output: make(chan [2][128]float32), stop: make(chan struct{})}
	s := Stream{gpu: g}
	var x [2][640]float32
	x[1][4] = 2
	got := s.infer(&x)
	if s.gpu != nil || got != new(Stream).infer(&x) {
		t.Fatal("GPU timeout did not return current CPU output")
	}
	select {
	case <-g.stop:
	default:
		t.Fatal("worker still running")
	}
	s.Close()
}

func TestRealTimeVoice(t *testing.T) {
	if os.Getenv("GOMEET_TEST_OPENCL") != "1" {
		t.Skip("opt in to GPU test")
	}
	for _, mode := range []string{"generic", "personal"} {
		t.Run(mode, func(t *testing.T) {
			var p *Profile
			if mode == "personal" {
				p = testProfile(t)
			}
			measureStream(t, p)
		})
	}
}

func measureStream(t *testing.T, p *Profile) {
	cpu, gpu := New(p, false), New(p, true)
	defer func() {
		gpu.Close()
		until := time.Now().Add(3 * time.Second)
		for len(gpuSlot) > 0 && time.Now().Before(until) {
			time.Sleep(time.Millisecond)
		}
	}()
	if gpu.gpu == nil {
		t.Fatal("no worker")
	}
	worker := gpu.gpu
	var a, b, confirmed []time.Duration
	var warmup int
	rng := rand.New(rand.NewPCG(1, 573))
	var maxErr float64
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for f := 0; len(b) < 150 && f < 500; f++ {
		<-tick.C
		x := testFrame(f)
		for i := range x {
			x[i] += .025 * float32(rng.NormFloat64())
		}
		y := x
		completed := worker.completed
		start := time.Now()
		cpu.Apply(&x)
		mid := time.Now()
		gpu.Apply(&y)
		end := time.Now()
		if worker.completed > completed {
			confirmed = append(confirmed, end.Sub(mid))
		} else if completed == 0 && gpu.gpu != nil {
			warmup++
			continue
		}
		a = append(a, mid.Sub(start))
		b = append(b, end.Sub(mid))
		for i, v := range x {
			maxErr = max(maxErr, math.Abs(float64(v-y[i])))
		}
	}
	t.Logf("OpenCL %d frames, CPU fallback %d frames, excluded warmup %d frames", len(confirmed), len(b)-len(confirmed), warmup)
	for label, times := range map[string][]time.Duration{"cpu": a, "gpu-enabled": b, "opencl-only": confirmed} {
		if len(times) == 0 {
			continue
		}
		slices.Sort(times)
		n := len(times)
		t.Logf("%s end to end 20 ms frame, median %v p95 %v max %v; max PCM difference %.2g", label, times[(n-1)/2], times[(95*n-1)/100], times[n-1], maxErr)
	}
	if maxErr > 1e-5 || len(confirmed) != 150 {
		t.Fatal("CPU/GPU mismatch, device unavailable or missed deadline", maxErr, len(confirmed))
	}
}

func BenchmarkStream(b *testing.B) {
	b.Run("generic", func(b *testing.B) { benchStream(b, nil) })
	b.Run("personal", func(b *testing.B) { benchStream(b, testProfile(b)) })
}

func benchStream(b *testing.B, p *Profile) {
	s := New(p, false)
	source := testFrame(4)
	s.Apply(&source)
	b.ReportAllocs()
	for b.Loop() {
		frame := source
		s.Apply(&frame)
	}
}

// Check the 187.5 Hz band nearest the fundamental of a steady noisy signal.
func TestNoiseGainFlutter(t *testing.T) {
	t.Run("VoiceMask", func(t *testing.T) { checkFlutter(t, false) })
	t.Run("SSM", func(t *testing.T) { checkFlutter(t, true) })
}

func checkFlutter(t *testing.T, ssm bool) {
	rng := rand.New(rand.NewPCG(71, 81))
	for _, amplitude := range []float64{.002, .003, .004, .005, .006, .008, .01} {
		reducer := NewModel(nil, false, ssm)
		var prev, peak float64
		var transitions int
		for f := 0; f < 200; f++ {
			var frame [(2 * hop)]float32
			for i := range frame {
				p := 2 * math.Pi * 180 * float64(f*(2*hop)+i) / 48000
				frame[i] = float32(amplitude*(math.Sin(p)+.55*math.Sin(3*p)+.2*math.Sin(6*p)) + .004*rng.NormFloat64())
			}
			reducer.Apply(&frame)
			gain := float64(reducer.gain[3])
			if f > 50 {
				delta := math.Abs(prev - gain)
				peak = max(peak, delta)
				if delta > .2 {
					transitions++
				}
			}
			prev = gain
		}
		t.Logf("amplitude %.4f: peak %.3f transitions %d", amplitude, peak, transitions)
		if transitions != 0 {
			t.Errorf("abrupt gain changes at a steady signal level")
		}
	}
}

func TestEnrollmentTemplates(t *testing.T) {
	rng := rand.New(rand.NewPCG(123, 45))
	var e Enrollment
	for range 400 {
		var f [2 * hop]float32
		for i := range f {
			f[i] = float32(.05 * rng.NormFloat64())
		}
		if e.Add(&f) {
			t.Fatal("steady broadband noise counted as speech")
		}
	}
	p := testProfile(t)
	if p.Templates[0] == p.Templates[1] {
		t.Fatal("templates collapsed")
	}
	short, _ := json.Marshal(map[string]any{"version": 2, "shape": p.Shape, "templates": p.Templates[:7]})
	var got Profile
	if err := json.Unmarshal(short, &got); err != nil || got.Valid() {
		t.Fatal("accepted incomplete template bank")
	}
	var partial [64]*float32
	partial[0] = &p.Shape[0]
	malformed, _ := json.Marshal(map[string]any{"version": 1, "shape": partial})
	if err := json.Unmarshal(malformed, &got); err != nil || got.Valid() {
		t.Fatal("accepted null coefficient")
	}
	legacy, _ := json.Marshal(map[string]any{"version": 1, "shape": p.Shape})
	if err := json.Unmarshal(legacy, &got); err != nil || !got.Valid() {
		t.Fatal("legacy enrollment lost")
	}
	s := New(nil, false)
	f := testFrame(1)
	s.Apply(&f)
	if !s.SetProfile(&got) || s.profile == nil || s.profile == &got {
		t.Fatal("legacy snapshot")
	}
	clear(f[:])
	s.Apply(&f)
	if f == [2 * hop]float32{} || s.hops != 4 {
		t.Fatal("profile switch discarded overlap")
	}
}

func TestGPUFrameAccounting(t *testing.T) {
	// Receive one valid pair, then leave the worker unavailable. A timer
	// from the first dispatch cannot prove that the next frame used it.
	g := &gpuWorker{input: make(chan gpuRequest, 1), output: make(chan [2][128]float32, 1), stop: make(chan struct{})}
	s := Stream{gpu: g}
	defer s.Close()
	var x [2][640]float32
	g.output <- [2][128]float32{}
	s.infer(&x)
	if g.completed != 1 {
		t.Fatal("did not count successful OpenCL result")
	}
	if got := s.infer(&x); got != new(Stream).infer(&x) || g.completed != 1 {
		t.Fatal("counted CPU fallback as GPU")
	}
}
