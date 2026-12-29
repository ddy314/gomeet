//go:build amd64 && ((linux && !android) || windows)

package accelerator

import (
	"math"
	"math/rand/v2"
	"os"
	"slices"
	"testing"
	"time"
	"unsafe"
)

func TestGPUSelection(t *testing.T) {
	var available uintptr
	cl := bindings{
		GetPlatformIDs: func(n uint32, ids *uintptr, count *uint32) int32 {
			if n == 0 {
				*count = 2
			} else {
				copy(unsafe.Slice(ids, n), []uintptr{1, 2})
			}
			return 0
		},
		GetDeviceIDs: func(platform uintptr, kind uint64, _ uint32, id *uintptr, _ *uint32) int32 {
			if kind != deviceTypeGPU {
				t.Fatal("requested a non-GPU device")
			}
			if platform != available {
				return -1
			}
			*id = 12
			return 0
		},
	}
	if _, err := cl.gpu(); err == nil {
		t.Fatal("accepted CPU-only platforms")
	}
	available = 2
	if id, err := cl.gpu(); err != nil || id != 12 {
		t.Fatalf("missed GPU on second platform: %d, %v", id, err)
	}
}

func TestInvalidInput(t *testing.T) {
	if d, err := Open(make([]float32, modelSize-1)); err == nil || d != nil {
		t.Fatal("accepted malformed model")
	}
	d := new(Device)
	d.Close()
	if d.Infer(new([2][640]float32), new([2][128]float32), false) == nil {
		t.Fatal("inference succeeded on a closed device")
	}
}

func TestTranspose(t *testing.T) {
	w := make([]float32, modelSize)
	for i := range w {
		w[i] = float32(i)
	}
	packed := transpose(w)
	// Last neuron in each layer, second input, then last bias.
	for _, tc := range []struct{ start, inputs, outputs int }{
		{0, 384, 768}, {295680, 768, 768}, {886272, 768, 64},
		{935488, 1024, 768}, {1722688, 768, 512}, {2116416, 512, 64},
	} {
		i := tc.start + 2*tc.outputs - 1
		j := tc.start + (tc.outputs-1)*tc.inputs + 1
		end := tc.start + (tc.inputs+1)*tc.outputs - 1
		if packed[i] != float32(j) || packed[end] != float32(end) {
			t.Fatalf("wrong layout at offset %d", tc.start)
		}
	}
}

// Evaluate the original row-major matrices independently, in double precision.
func reference(weights []float32, input [640]float32) []float64 {
	x := make([]float64, len(input))
	for i, f := range input {
		x[i] = float64(f)
	}
	layer := func(x []float64, width int) []float64 {
		y := make([]float64, width)
		for i := range y {
			for j, f := range x {
				y[i] += f * float64(weights[i*len(x)+j])
			}
			y[i] += float64(weights[len(x)*width+i])
			if width == 64 {
				y[i] = 1 / (1 + math.Exp(-y[i]))
			} else {
				y[i] = max(0, y[i])
			}
		}
		weights = weights[(len(x)+1)*width:]
		return y
	}
	trunk := layer(layer(x[:384], 768), 768)
	generic := layer(trunk, 64)
	conditioned := append(trunk, x[384:]...)
	personal := layer(layer(layer(conditioned, 768), 512), 64)
	return append(generic, personal...)
}

// GOMEET_TEST_OPENCL=1 go test -count=1 -v ./internal/voice/accelerator
func TestGPU(t *testing.T) {
	if os.Getenv("GOMEET_TEST_OPENCL") != "1" {
		t.Skip("set GOMEET_TEST_OPENCL=1 to use a real GPU")
	}
	rng := rand.New(rand.NewPCG(1, 12345))
	weights := make([]float32, modelSize)
	for i := range weights {
		weights[i] = float32(rng.NormFloat64() * 0.05)
	}
	start := time.Now()
	d, err := Open(weights)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	t.Logf("Open took %v, %d lanes per hop", time.Since(start), d.groupSize)

	var input [2][640]float32
	var full, generic [2][128]float32
	var maxErr [2]float64
	for frame := range 32 {
		for hop := range input {
			if frame == 0 && hop == 0 {
				continue // One zero input alongside a random input.
			}
			for i := range input[hop] {
				input[hop][i] = float32(rng.NormFloat64())
			}
		}
		if err := d.Infer(&input, &full, true); err != nil {
			t.Fatal(err)
		}
		if err := d.Infer(&input, &generic, false); err != nil {
			t.Fatal(err)
		}
		for hop := range input {
			if !slices.Equal(generic[hop][:64], full[hop][:64]) {
				t.Fatalf("frame %d hop %d: generic mask depends on mode", frame, hop)
			}
			for _, v := range generic[hop][64:] {
				if v != 0 {
					t.Fatalf("frame %d hop %d: stale personal mask", frame, hop)
				}
			}
			for i, want := range reference(weights, input[hop]) {
				diff := math.Abs(want - float64(full[hop][i]))
				if !(diff <= 1e-5) {
					t.Fatalf("frame %d hop %d channel %d: got %g want %g", frame, hop, i, full[hop][i], want)
				}
				maxErr[i/64] = max(maxErr[i/64], diff)
			}
		}
	}
	t.Logf("maximum absolute error: generic %.3g, personal %.3g", maxErr[0], maxErr[1])

	// Verify the strided path used by GPUs with smaller work-groups.
	if d.groupSize > 256 {
		group := d.groupSize
		d.groupSize, d.globalSize = 256, 512
		var small [2][128]float32
		if err := d.Infer(&input, &small, true); err != nil {
			t.Fatal(err)
		}
		if small != full {
			t.Fatal("work-group size changed output")
		}
		d.groupSize, d.globalSize = group, 2*group
	}

	// Measure the microphone cadence, including driver wake-up costs.
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for _, personal := range []bool{false, true} {
		var elapsed [100]time.Duration
		for i := range elapsed {
			<-ticker.C
			start := time.Now()
			if err := d.Infer(&input, &full, personal); err != nil {
				t.Fatal(err)
			}
			elapsed[i] = time.Since(start)
		}
		slices.Sort(elapsed[:])
		t.Logf("personal=%t, one two-hop dispatch every 20 ms, 100 samples: median %v, p95 %v, max %v", personal, elapsed[49], elapsed[94], elapsed[99])
	}
	d.Close()
	if d.Infer(&input, &full, true) == nil {
		t.Fatal("closed device still usable")
	}
}
