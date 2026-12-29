//go:build amd64 && ((linux && !android) || windows)

package accelerator

import (
	"math"
	"math/rand/v2"
	"os"
	"slices"
	"testing"
	"time"
)

func TestSSMFailure(t *testing.T) {
	if d, err := OpenSSM(nil); err == nil || d != nil {
		t.Fatal("accepted malformed SSM model")
	}
	var x [2][768]float32
	var output [2][128]float32
	var next [1024]float32
	var film [2048]float32
	var d SSMDevice
	d.Close()
	if d.Reset(&next, &film) == nil || d.Infer(&x, &output, &next) == nil {
		t.Fatal("closed device is still usable")
	}

	// Simulate a failed read after a successful dispatch. The driver's
	// state may have advanced, but neither CPU result may be committed.
	finished := false
	d.dev.kernel, d.ready = 1, true
	cl := &d.dev.cl
	cl.EnqueueWriteBuffer = func(uintptr, uintptr, uint32, uintptr, uintptr, *float32, uint32, uintptr, uintptr) int32 { return 0 }
	cl.EnqueueNDRangeKernel = func(uintptr, uintptr, uint32, uintptr, *uintptr, *uintptr, uint32, uintptr, uintptr) int32 { return 0 }
	cl.EnqueueReadBuffer = func(uintptr, uintptr, uint32, uintptr, uintptr, *float32, uint32, uintptr, uintptr) int32 { return -5 }
	cl.Finish = func(uintptr) int32 { finished = true; return 0 }
	output[0][0], next[0] = 1, 2
	if d.Infer(&x, &output, &next) == nil || d.ready || !finished || output[0][0] != 1 || next[0] != 2 {
		t.Fatal("failed inference did not drain the queue and preserve the last checkpoint")
	}
	if err := d.Reset(&next, &film); err != nil || !d.ready {
		t.Fatal("failed to recover using CPU checkpoint", err)
	}
}

// Evaluate one hop at a time in double precision from the original weights.
func referenceSSM(w []float32, input [768]float32, state *[1024]float64, film *[2048]float32) []float64 {
	layer := func(x []float64, width int) []float64 {
		y := make([]float64, width)
		for i := range y {
			y[i] = float64(w[len(x)*width+i])
			for j, f := range x {
				y[i] += f * float64(w[i*len(x)+j])
			}
			if width != 128 {
				y[i] = max(0, y[i])
			}
		}
		w = w[(len(x)+1)*width:]
		return y
	}
	x := make([]float64, len(input))
	for i, f := range input {
		x[i] = float64(f)
	}
	z := layer(x, 1024)
	for i := range z {
		d, c := float64(w[i]), float64(w[1024+i])
		state[i] = d*state[i] + (1-d)*z[i]
		z[i] = max(0, (z[i]+c*state[i])*(1+float64(film[i]))+float64(film[1024+i]))
	}
	w = w[2048:]
	y := layer(layer(layer(z, 1024), 1024), 128)
	for i := range 64 {
		y[i] = 1 / (1 + math.Exp(-y[i]))
		y[64+i] = 0.5 * math.Tanh(y[64+i])
	}
	return y
}

func TestSSMGPU(t *testing.T) {
	if os.Getenv("GOMEET_TEST_OPENCL") != "1" {
		t.Skip("set GOMEET_TEST_OPENCL=1 to use a real GPU")
	}
	rng := rand.New(rand.NewPCG(5, 12345))
	weights := make([]float32, ssmModelSize)
	for i := range weights {
		weights[i] = float32(rng.NormFloat64() * 0.04)
	}
	for i := range 1024 {
		off := (768+1)*1024 + i
		weights[off], weights[off+1024] = rng.Float32(), 2*rng.Float32()-1
	}
	d, err := OpenSSM(weights)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	var input [2][768]float32
	var mask [2][128]float32
	var initial, next [1024]float32
	var film [2048]float32
	var maxMaskErr, maxStateErr float64
	for mode := range 2 {
		var state [1024]float64
		if mode == 1 {
			for i := range film {
				film[i] = rng.Float32() - 0.5
			}
			for i := range initial {
				initial[i] = rng.Float32()
				state[i] = float64(initial[i])
			}
			if err := d.Reset(&initial, &film); err != nil {
				t.Fatal(err)
			}
		}
		for frame := range 3 {
			for h := range input {
				for i := range input[h] {
					input[h][i] = float32(rng.NormFloat64())
				}
			}
			checkpoint := next
			if frame == 0 {
				checkpoint = initial
			}
			if err := d.Infer(&input, &mask, &next); err != nil {
				t.Fatal(err)
			}
			for h := range input {
				for i, want := range referenceSSM(weights, input[h], &state, &film) {
					maxMaskErr = max(maxMaskErr, math.Abs(want-float64(mask[h][i])))
				}
			}
			for i, want := range state {
				maxStateErr = max(maxStateErr, math.Abs(want-float64(next[i])))
			}
			if !(maxMaskErr <= 2e-5 && maxStateErr <= 2e-5) {
				t.Fatalf("mode %d frame %d: max error mask %g, state %g", mode, frame, maxMaskErr, maxStateErr)
			}

			// Restore a CPU checkpoint and change only the future hop.
			changed := input
			clear(changed[1][:])
			var replay [2][128]float32
			var replayState [1024]float32
			for _, x := range []*[2][768]float32{&changed, &input} {
				if err := d.Reset(&checkpoint, &film); err != nil {
					t.Fatal(err)
				}
				if err := d.Infer(x, &replay, &replayState); err != nil {
					t.Fatal(err)
				}
				if replay[0] != mask[0] {
					t.Fatal("first hop depends on future input or stale state")
				}
			}
			if replay != mask || replayState != next {
				t.Fatal("checkpoint replay changed mask or state")
			}
		}
	}
	t.Logf("maximum absolute error vs float64: mask %.3g, state %.3g", maxMaskErr, maxStateErr)
	var elapsed [100]time.Duration
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for i := range elapsed {
		<-ticker.C
		start := time.Now()
		if err := d.Infer(&input, &mask, &next); err != nil {
			t.Fatal(err)
		}
		elapsed[i] = time.Since(start)
	}
	slices.Sort(elapsed[:])
	t.Logf("%d lanes, 100 warmed 20 ms frames: P50 %v, P95 %v, P99 %v, max %v", d.dev.groupSize, elapsed[49], elapsed[94], elapsed[98], elapsed[99])
}
