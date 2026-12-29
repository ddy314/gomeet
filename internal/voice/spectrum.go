package voice

import (
	"math"
	"math/bits"
)

// One sine-windowed 20 ms frame per 10 ms hop at 48 kHz. Analysis and
// synthesis windows multiply to a partition of unity. Only the previous
// hop is retained. The extra 64 FFT samples are zero padding.
const (
	hop  = 480
	size = 1024
)

var window [2 * hop]float32
var roots [size / 2]complex64
var reverse [size]int
var bandOf [161]int

func init() {
	for i := range window {
		window[i] = float32(math.Sin(math.Pi * (float64(i) + .5) / (2 * hop)))
	}
	for i := range roots {
		s, c := math.Sincos(-2 * math.Pi * float64(i) / size)
		roots[i] = complex(float32(c), float32(s))
	}
	for i := range reverse {
		reverse[i] = int(bits.Reverse16(uint16(i)) >> 6)
	}
	// 32 single bins for pitch and low harmonics. Wider groups for
	// formants and consonants. The model sees bins 1..160 (up to 7.5 kHz).
	k := 1
	for b := range 64 {
		w := 1
		switch {
		case b >= 56:
			w = 8
		case b >= 48:
			w = 4
		case b >= 32:
			w = 2
		}
		for range w {
			bandOf[k] = b
			k++
		}
	}
}

func fft(x *[size]complex64) {
	for i, j := range reverse {
		if i < j {
			x[i], x[j] = x[j], x[i]
		}
	}
	for half := 1; half < size; half *= 2 {
		step := size / (2 * half)
		for start := 0; start < size; start += 2 * half {
			for j := 0; j < half; j++ {
				i := start + j
				a, b := x[i], x[i+half]*roots[j*step]
				x[i], x[i+half] = a+b, a-b
			}
		}
	}
}

type spectrum struct {
	prev, overlap [hop]float32
}

func (s *spectrum) analyze(x []float32, bins *[size]complex64) (power [64]float32) {
	for i, old := range s.prev {
		bins[i] = complex(window[i]*old, 0)
		bins[i+hop] = complex(window[i+hop]*x[i], 0)
		s.prev[i] = x[i]
	}
	clear(bins[2*hop:])
	fft(bins)
	for k := 1; k < len(bandOf); k++ {
		y := bins[k]
		power[bandOf[k]] += real(y)*real(y) + imag(y)*imag(y)
	}
	return power
}

func (s *spectrum) synthesize(x []float32, bins *[size]complex64, gain *[64]float32) {
	s.synthesizeComplex(x, bins, gain, nil)
}

func (s *spectrum) synthesizeComplex(x []float32, bins *[size]complex64, gain *[64]float32, quadrature []float32) {
	// Keep sibilants above the training band. Attenuate the very high
	// end conservatively according to the adjacent four speech bands.
	top := .25 * (gain[60] + gain[61] + gain[62] + gain[63])
	bins[0] *= complex(gain[0], 0)
	for k := 1; k <= size/2; k++ {
		g, q := top, float32(0)
		if k < len(bandOf) {
			g = gain[bandOf[k]]
			if quadrature != nil {
				q = quadrature[bandOf[k]]
			}
		}
		// IFFT via conj(FFT(conj(X))). Only the real output is needed.
		v := bins[k] * complex(g, q)
		bins[k], bins[size-k] = complex(real(v), -imag(v)), v
	}
	fft(bins)
	for i := range hop {
		y := real(bins[i])*(window[i]/size) + s.overlap[i]
		x[i] = max(-1, min(1, y))
		s.overlap[i] = real(bins[i+hop]) * (window[i+hop] / size)
	}
}
