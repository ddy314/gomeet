package cpu

import (
	"math"
	"math/rand/v2"
	"testing"
)

func sample(seed uint64) ([]float32, [2][640]float32) {
	r := rand.New(rand.NewPCG(seed, 42))
	w := make([]float32, Parameters)
	for i := range w {
		w[i] = (r.Float32() - .5) * .18
	}
	var x [2][640]float32
	for h := range x {
		for i := range x[h] {
			x[h][i] = (r.Float32() - .5) * 4
		}
	}
	return w, x
}

// Evaluate one hop in float64 with separate buffers for every layer.
func reference(w []float32, input [640]float32) []float64 {
	layer := func(x []float64, rows int, relu bool) []float64 {
		y := make([]float64, rows)
		for row := range y {
			for _, v := range x {
				y[row] += v * float64(w[0])
				w = w[1:]
			}
		}
		for row := range y {
			z := y[row] + float64(w[row])
			if relu {
				y[row] = max(z, 0)
			} else {
				y[row] = 1 / (1 + math.Exp(-z))
			}
		}
		w = w[rows:]
		return y
	}
	var x [640]float64
	for i, v := range input {
		x[i] = float64(v)
	}
	shared := layer(layer(x[:384], 768, true), 768, true)
	generic := layer(shared, 64, false)
	conditioned := layer(append(shared, x[384:]...), 768, true)
	personal := layer(layer(conditioned, 512, true), 64, false)
	if len(w) != 0 {
		panic("unexpected trailing weights")
	}
	return append(generic, personal...)
}

func TestInfer(t *testing.T) {
	var maxErr float64
	for seed := range uint64(3) {
		w, x := sample(seed)
		var y [2][128]float32
		Infer(w, &x, &y, true)
		full := y
		for h := range x {
			for i, want := range reference(w, x[h]) {
				err := math.Abs(float64(y[h][i]) - want)
				if !(err <= 1e-5) {
					t.Fatalf("seed %d hop %d band %d: got %g, want %g", seed, h, i, y[h][i], want)
				}
				maxErr = max(maxErr, err)
			}
			// The generic head must ignore all conditioning features.
			for i := 384; i < len(x[h]); i++ {
				x[h][i] = float32(math.NaN())
			}
		}
		Infer(w, &x, &y, false)
		for h := range y {
			clear(full[h][64:])
		}
		if y != full {
			t.Fatal("generic inference changed the shared mask or retained personal output")
		}
	}
	t.Logf("maximum absolute mask error %.3g", maxErr)
}

func TestInferAllocations(t *testing.T) {
	w, x := sample(1)
	var y [2][128]float32
	for _, personal := range []bool{false, true} {
		if n := testing.AllocsPerRun(5, func() { Infer(w, &x, &y, personal) }); n != 0 {
			t.Fatalf("personal=%t: %g allocations per pair of hops", personal, n)
		}
	}
}

func BenchmarkInfer(b *testing.B) {
	w, x := sample(1)
	for _, mode := range []struct {
		name     string
		personal bool
	}{
		{"Generic", false},
		{"Personal", true},
	} {
		b.Run(mode.name, func(b *testing.B) {
			var y [2][128]float32
			b.ReportAllocs()
			for b.Loop() {
				Infer(w, &x, &y, mode.personal)
			}
		})
	}
}
