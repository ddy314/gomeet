package cpu

import "math"

// Each linear layer stores a row-major matrix followed by its bias vector.
const (
	SSMParameters     = (768+1)*1024 + 2*1024 + 2*(1024+1)*1024 + (1024+1)*128
	SpeakerParameters = (64+1)*256 + (256+1)*128
	FiLMParameters    = (128 + 1) * 2048
)

// InferSSM evaluates two consecutive hops and advances the stream's state
// in place. Each output contains 64 real and 64 imaginary mask values.
// A nil or zero FiLM vector selects generic enhancement.
func InferSSM(w []float32, input *[2][768]float32, output *[2][128]float32, state *[1024]float32, film *[2048]float32) {
	if len(w) < SSMParameters {
		panic("voice: incomplete SSM weights")
	}
	var a, b [2][1024]float32
	w = dense(w, input[0][:], input[1][:], a[0][:], a[1][:], false)
	decay, c := w[:1024], w[1024:2048]
	w = w[2048:]
	// Only the recurrence depends on hop order. All matrix multiplies can
	// reuse each row of weights across both hops without adding lookahead.
	for h := range a {
		recurrence(&a[h], (*[1024]float32)(decay), (*[1024]float32)(c), state, film)
	}
	w = dense(w, a[0][:], a[1][:], b[0][:], b[1][:], false)
	w = dense(w, b[0][:], b[1][:], a[0][:], a[1][:], false)
	linear(w, a[0][:], a[1][:], output[0][:], output[1][:])
	for h := range output {
		for i := range 64 {
			output[h][i] = float32(1 / (1 + math.Exp(-float64(output[h][i]))))
			output[h][64+i] = float32(.5 * math.Tanh(float64(output[h][64+i])))
		}
	}
}

// Speaker encodes each reference separately and averages the nine embeddings.
func Speaker(w []float32, refs *[9][64]float32) (embedding [128]float32) {
	if len(w) < SpeakerParameters {
		panic("voice: incomplete speaker weights")
	}
	var hidden [2][256]float32
	var out [2][128]float32
	for i := 0; i < len(refs); i += 2 {
		// Reuse the dual-hop kernel for the odd last reference, counting it once.
		j := min(i+1, len(refs)-1)
		tail := dense(w, refs[i][:], refs[j][:], hidden[0][:], hidden[1][:], false)
		linear(tail, hidden[0][:], hidden[1][:], out[0][:], out[1][:])
		for h := 0; h <= j-i; h++ {
			for k, v := range out[h] {
				embedding[k] += v
			}
		}
	}
	for k := range embedding {
		embedding[k] /= float32(len(refs))
	}
	return embedding
}

// FiLM projects an enrolled speaker embedding to scale offsets and shifts.
// The result can be cached for the lifetime of the speaker profile and model.
func FiLM(w []float32, embedding *[128]float32) (film [2048]float32) {
	if len(w) < FiLMParameters {
		panic("voice: incomplete FiLM weights")
	}
	var unused [2048]float32
	linear(w, embedding[:], embedding[:], film[:], unused[:])
	return film
}

func linear(w, x0, x1, y0, y1 []float32) {
	n := len(x0) * len(y0)
	matVec(w[:n], x0, x1, y0, y1)
	for i, bias := range w[n : n+len(y0)] {
		y0[i] += bias
		y1[i] += bias
	}
}

func recurrenceGo(a, decay, c, state *[1024]float32, film *[2048]float32) {
	for i, z := range a {
		d := decay[i]
		state[i] = d*state[i] + (1-d)*z
		v := z + c[i]*state[i]
		if film != nil {
			v = v*(1+film[i]) + film[1024+i]
		}
		a[i] = max(0, v)
	}

}
