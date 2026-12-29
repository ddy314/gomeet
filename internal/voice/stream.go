package voice

import "math"

// Stream belongs to one unmuted microphone. Never carry the overlap,
// normalization history or an outstanding GPU job across a device change.
type Stream struct {
	profile                Profile
	spec                   spectrum
	power, amplitude, gain [64]float32
	started                bool
	target, total          float32
	gpu                    *gpuWorker
}

func New(profile *Profile, gpu bool) *Stream {
	if !profile.Valid() {
		return nil
	}
	s := &Stream{profile: *profile}
	if gpu {
		s.gpu = startGPU()
	}
	return s
}

// Use the same per-band recurrences as scripts/voice/train.py. Comparing
// rolling spectral colour with enrollment makes conditioning independent
// of the recording volume. The short-time change feature tracks onsets.
func (s *Stream) features(p [64]float32) (x [256]float32) {
	var total float32
	for _, v := range p {
		total += v
	}
	mean := max(total/64, 1e-12)
	const alpha = .07
	eps := mean * 1e-5
	for i, v := range p {
		a := float32(math.Sqrt(float64(v)))
		if !s.started {
			s.power[i], s.amplitude[i] = v, a
		} else {
			s.power[i] += alpha * (v - s.power[i])
			s.amplitude[i] += alpha * (a - s.amplitude[i])
		}
		x[i] = .25*float32(math.Log(float64(v/mean+1e-5))) + .5
		x[i+64] = max(-2, min(2, .25*float32(math.Log(float64((v+eps)/(s.power[i]+eps))))))
	}
	rolling := shape(s.amplitude)
	for i, v := range s.profile.Shape {
		x[i+128] = v
		x[i+192] = rolling[i] - v
	}
	return x
}

// Apply consumes one 20 ms capture frame in place. Keep a soft floor so
// unfamiliar phonemes and mistaken speaker estimates never hard mute a
// band. Open faster than we close to protect the beginnings of words.
func (s *Stream) Apply(frame *[2 * hop]float32) {
	for i, v := range frame {
		if !(v >= -1 && v <= 1) {
			if v != v {
				v = 0
			}
			frame[i] = max(-1, min(1, v))
		}
	}
	// Both hops already arrived together. Submit them in one dispatch,
	// without collecting another frame or looking into the next hop.
	var inputs [2][256]float32
	var powers [2][64]float32
	first := !s.started
	var bins [2][size]complex64
	for h := range inputs {
		powers[h] = s.spec.analyze(frame[h*hop:], &bins[h])
		inputs[h] = s.features(powers[h])
		s.started = true
	}
	masks := s.infer(&inputs)
	for h, mask := range masks {
		// Ease off when most of the energy has consistently been assigned
		// to this speaker. This protects a lone speaker from colouration.
		var target, total float32
		for i, p := range powers[h] {
			total += p
			target += p * mask[i] * mask[i]
		}
		s.target += .035 * (target - s.target)
		s.total += .035 * (total - s.total)
		keep := min(1, max(0, (s.target/(s.total+1e-10)-.57)*4))
		for i, v := range mask {
			g := .14 + 1.11*v
			g += keep * (1.1 - g)
			if !first {
				speed := float32(.82)
				if g < s.gain[i] {
					speed = .55
				}
				g = s.gain[i] + speed*(g-s.gain[i])
			}
			s.gain[i] = g
		}
		first = false
		s.spec.synthesize(frame[h*hop:], &bins[h], &s.gain)
	}
}
