// Package cpu evaluates both hops of the voice mask model in one pass.
package cpu

import "math"

// Parameters includes a row-major matrix and one bias per row for each layer.
const Parameters = (384+1)*768 + (768+1)*768 + (768+1)*64 +
	(1024+1)*768 + (768+1)*512 + (512+1)*64

// Infer writes a generic mask, then a personal mask (zeros when disabled),
// for each hop. Weights must hold all Parameters and may be shared by streams.
func Infer(weights []float32, input *[2][640]float32, output *[2][128]float32, personal bool) {
	if len(weights) < Parameters {
		panic("voice: incomplete model weights")
	}

	// Reuse both hidden buffers. Leave space after the shared representation
	// for the conditioning features so it never needs to be copied.
	var a [2][768]float32
	var b [2][1024]float32
	w := dense(weights, input[0][:384], input[1][:384], a[0][:], a[1][:], false)
	w = dense(w, a[0][:], a[1][:], b[0][:768], b[1][:768], false)
	w = dense(w, b[0][:768], b[1][:768], output[0][:64], output[1][:64], true)
	if !personal {
		clear(output[0][64:])
		clear(output[1][64:])
		return
	}
	for h := range input {
		copy(b[h][768:], input[h][384:])
	}
	w = dense(w, b[0][:], b[1][:], a[0][:], a[1][:], false)
	w = dense(w, a[0][:], a[1][:], b[0][:512], b[1][:512], false)
	dense(w, b[0][:512], b[1][:512], output[0][64:], output[1][64:], true)
}

func dense(w, x0, x1, y0, y1 []float32, mask bool) []float32 {
	n := len(x0) * len(y0)
	bias := w[n : n+len(y0)]
	matVec(w[:n], x0, x1, y0, y1)
	for j, v := range bias {
		a, b := y0[j]+v, y1[j]+v
		if mask {
			y0[j] = float32(1 / (1 + math.Exp(-float64(a))))
			y1[j] = float32(1 / (1 + math.Exp(-float64(b))))
		} else {
			y0[j], y1[j] = max(0, a), max(0, b)
		}
	}
	return w[n+len(y0):]
}

func matVecGo(w, x0, x1, y0, y1 []float32) {
	n := len(x0)
	x1 = x1[:n]
	for j := range y0 {
		var a, b float32
		for i, v := range w[j*n : (j+1)*n] {
			a += v * x0[i]
			b += v * x1[i]
		}
		y0[j], y1[j] = a, b
	}
}
