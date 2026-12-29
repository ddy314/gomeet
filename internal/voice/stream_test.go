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
	if err != nil || len(data) > 1200 {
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
	if New(nil, true) != nil || New(p, true) != nil {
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
	g := &gpuWorker{input: make(chan [2][256]float32, 1), output: make(chan [2][64]float32), stop: make(chan struct{})}
	s := Stream{gpu: g}
	var x [2][256]float32
	x[1][4] = 2
	got := s.infer(&x)
	if s.gpu != nil || got[0] != inferCPU(&x[0]) || got[1] != inferCPU(&x[1]) {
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
	p := testProfile(t)
	cpu, gpu := New(p, false), New(p, true)
	defer gpu.Close()
	if gpu.gpu == nil {
		t.Fatal("no worker")
	}
	var a, b []time.Duration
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
		start := time.Now()
		cpu.Apply(&x)
		mid := time.Now()
		gpu.Apply(&y)
		end := time.Now()
		if gpu.gpu == nil {
			t.Fatalf("worker failed or timed out after %d frames", len(b))
		}
		if gpu.gpu.timer == nil {
			continue
		}
		a = append(a, mid.Sub(start))
		b = append(b, end.Sub(mid))
		for i, v := range x {
			maxErr = max(maxErr, math.Abs(float64(v-y[i])))
		}
	}
	if maxErr > 1e-5 || len(b) != 150 {
		t.Fatal("CPU/GPU mismatch or no OpenCL device", maxErr, len(b))
	}
	for label, times := range map[string][]time.Duration{"cpu": a, "opencl": b} {
		slices.Sort(times)
		t.Logf("%s end to end 20 ms frame, median %v p95 %v max %v; max PCM difference %.2g", label, times[74], times[142], times[149], maxErr)
	}
}

func BenchmarkStream(b *testing.B) {
	s := New(testProfile(b), false)
	source := testFrame(4)
	s.Apply(&source)
	b.ReportAllocs()
	for b.Loop() {
		frame := source
		s.Apply(&frame)
	}
}
