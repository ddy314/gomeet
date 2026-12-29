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
	if d.Infer(new([2][256]float32), new([2][64]float32)) == nil {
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
		{0, 256, 192}, {49344, 192, 128}, {74048, 128, 64},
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
func reference(weights []float32, input [256]float32) []float64 {
	x := make([]float64, len(input))
	for i, f := range input {
		x[i] = float64(f)
	}
	for _, width := range []int{192, 128, 64} {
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
		x = y
	}
	return x
}

// GOMEET_TEST_OPENCL=1 go test -count=1 -v ./internal/voice/accelerator
func TestGPU(t *testing.T) {
	if os.Getenv("GOMEET_TEST_OPENCL") != "1" {
		t.Skip("set GOMEET_TEST_OPENCL=1 to use a real GPU")
	}
	rng := rand.New(rand.NewPCG(1, 12345))
	weights := make([]float32, modelSize)
	for i := range weights {
		weights[i] = float32(rng.NormFloat64() * 0.1)
	}
	start := time.Now()
	d, err := Open(weights)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	t.Logf("Open took %v", time.Since(start))

	var input [2][256]float32
	var output [2][64]float32
	var maxErr float64
	for frame := range 32 {
		for hop := range input {
			if frame == 0 && hop == 0 {
				continue // One zero input alongside a random input.
			}
			for i := range input[hop] {
				input[hop][i] = float32(rng.NormFloat64())
			}
		}
		if err := d.Infer(&input, &output); err != nil {
			t.Fatal(err)
		}
		for hop := range input {
			for i, want := range reference(weights, input[hop]) {
				diff := math.Abs(want - float64(output[hop][i]))
				if !(diff <= 1e-5) {
					t.Fatalf("frame %d hop %d channel %d: got %g want %g", frame, hop, i, output[hop][i], want)
				}
				maxErr = max(maxErr, diff)
			}
		}
	}
	t.Logf("maximum absolute error %.3g", maxErr)
	var elapsed [100]time.Duration
	// Measure the microphone cadence, including driver wake-up costs.
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for i := range elapsed {
		<-ticker.C
		start := time.Now()
		if err := d.Infer(&input, &output); err != nil {
			t.Fatal(err)
		}
		elapsed[i] = time.Since(start)
	}
	slices.Sort(elapsed[:])
	t.Logf("one two-hop dispatch every 20 ms, 100 samples: median %v, p95 %v, max %v", elapsed[49], elapsed[94], elapsed[99])
	d.Close()
	if d.Infer(&input, &output) == nil {
		t.Fatal("closed device still usable")
	}
}
