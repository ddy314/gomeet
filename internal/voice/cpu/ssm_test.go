package cpu

import (
	"math"
	"math/rand/v2"
	"testing"
)

func fillSample(r *rand.Rand, x []float32, scale float32) {
	for i := range x {
		x[i] = (r.Float32() - .5) * scale
	}
}

func sampleSSM(r *rand.Rand) []float32 {
	w := make([]float32, SSMParameters)
	fillSample(r, w, .12)
	const offset = 769 * 1024
	for i := range 1024 {
		w[offset+i] = r.Float32()
		w[offset+1024+i] = 4*r.Float32() - 2
	}
	// Include both a fixed state and an instantaneous update.
	w[offset], w[offset+1] = 1, 0
	return w
}

func float64s(x []float32) []float64 {
	y := make([]float64, len(x))
	for i, v := range x {
		y[i] = float64(v)
	}
	return y
}

// Independent scalar reference, consuming one matrix and bias at a time.
func referenceLinear(w []float32, x []float64, rows int, relu bool) ([]float32, []float64) {
	y := float64s(w[rows*len(x) : rows*(len(x)+1)])
	for row := range y {
		for col, v := range x {
			y[row] += float64(w[row*len(x)+col]) * v
		}
		if relu {
			y[row] = max(0, y[row])
		}
	}
	return w[rows*(len(x)+1):], y
}

func referenceSSM(w []float32, input []float32, state []float64, film []float32) []float64 {
	w, z := referenceLinear(w, float64s(input), 1024, true)
	for i, v := range z {
		d := float64(w[i])
		state[i] = d*state[i] + (1-d)*v
		z[i] = max(0, (v+float64(w[1024+i])*state[i])*(1+float64(film[i]))+float64(film[1024+i]))
	}
	w, b := referenceLinear(w[2048:], z, 1024, true)
	w, q := referenceLinear(w, b, 1024, true)
	w, out := referenceLinear(w, q, 128, false)
	if len(w) != 0 {
		panic("unexpected trailing SSM weights")
	}
	for i := range 64 {
		out[i] = 1 / (1 + math.Exp(-out[i]))
		out[64+i] = .5 * math.Tanh(out[64+i])
	}
	return out
}

func checkVector(t *testing.T, name string, got []float32, want []float64) {
	t.Helper()
	for i, v := range want {
		if !(math.Abs(float64(got[i])-v) <= 1e-5) {
			t.Fatalf("%s[%d] = %g, want %g", name, i, got[i], v)
		}
	}
}

func TestInferSSM(t *testing.T) {
	r := rand.New(rand.NewPCG(10, 12))
	w := sampleSSM(r)
	var state [1024]float32
	var film [2048]float32
	var x [2][768]float32
	var y [2][128]float32
	fillSample(r, state[:], 2)
	wantState := float64s(state[:])
	for pair := range 3 {
		for h := range x {
			fillSample(r, x[h][:], 2)
		}
		if pair == 1 {
			fillSample(r, film[:], 2.5)
		}
		initial := state
		InferSSM(w, &x, &y, &state, &film)
		for h := range x {
			want := referenceSSM(w, x[h][:], wantState, film[:])
			checkVector(t, "mask", y[h][:], want)
		}
		checkVector(t, "state", state[:], wantState)
		if pair == 0 {
			var generic [2][128]float32
			InferSSM(w, &x, &generic, &initial, nil)
			if generic != y || initial != state {
				t.Fatal("nil and zero conditioning disagree")
			}
		}
	}
}

func TestSpeakerAndFiLM(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	speaker := make([]float32, SpeakerParameters)
	project := make([]float32, FiLMParameters)
	fillSample(r, speaker, .3)
	fillSample(r, project, .3)
	var refs [9][64]float32
	var mean [128]float64
	for i := range refs {
		fillSample(r, refs[i][:], 3)
		w, hidden := referenceLinear(speaker, float64s(refs[i][:]), 256, true)
		w, out := referenceLinear(w, hidden, 128, false)
		if len(w) != 0 {
			t.Fatal("unexpected trailing speaker weights")
		}
		for j, v := range out {
			mean[j] += v / 9
		}
	}
	embedding := Speaker(speaker, &refs)
	checkVector(t, "embedding", embedding[:], mean[:])
	tail, want := referenceLinear(project, mean[:], 2048, false)
	if len(tail) != 0 {
		t.Fatal("unexpected trailing FiLM weights")
	}
	film := FiLM(project, &embedding)
	checkVector(t, "film", film[:], want)
}

func TestInferSSMAllocations(t *testing.T) {
	w := sampleSSM(rand.New(rand.NewPCG(1, 2)))
	var x [2][768]float32
	var y [2][128]float32
	var state [1024]float32
	var film [2048]float32
	if n := testing.AllocsPerRun(5, func() {
		InferSSM(w, &x, &y, &state, &film)
	}); n != 0 {
		t.Fatalf("%g allocations per pair of hops", n)
	}
}

func BenchmarkInferSSM(b *testing.B) {
	r := rand.New(rand.NewPCG(1, 2))
	w := sampleSSM(r)
	var x [2][768]float32
	var y [2][128]float32
	var state [1024]float32
	var film [2048]float32
	for h := range x {
		fillSample(r, x[h][:], 2)
	}
	fillSample(r, film[:], 1)
	b.ReportAllocs()
	for b.Loop() {
		InferSSM(w, &x, &y, &state, &film)
	}
}

func TestRecurrence(t *testing.T) {
	r := rand.New(rand.NewPCG(12, 34))
	var d, c, s, ref [1024]float32
	var film [2048]float32
	fillSample(r, film[:], 1)
	fillSample(r, c[:], 2)
	for i := range d {
		d[i] = r.Float32()
	}
	for h := range 100 {
		var a [1024]float32
		fillSample(r, a[:], 2)
		expect := a
		cond := &film
		if h%2 == 0 {
			cond = nil
		}
		recurrence(&a, &d, &c, &s, cond)
		recurrenceGo(&expect, &d, &c, &ref, cond)
		if a != expect || s != ref {
			t.Fatalf("state or output differed at hop %d", h)
		}
	}
}

func BenchmarkRecurrence(b *testing.B) {
	for _, tc := range []struct {
		name string
		fn   func(*[1024]float32, *[1024]float32, *[1024]float32, *[1024]float32, *[2048]float32)
	}{{"scalar", recurrenceGo}, {"native", recurrence}} {
		b.Run(tc.name, func(b *testing.B) {
			var a, d, c, s [1024]float32
			var film [2048]float32
			for b.Loop() {
				tc.fn(&a, &d, &c, &s, &film)
			}
		})
	}
}
