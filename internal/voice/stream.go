package voice

import "math"

const Delay = hop

// FrameStats counts committed 20 ms packets on the stream owner goroutine.
type FrameStats struct{ Frames, GPU, Timeouts uint64 }

func (s *Stream) Stats() FrameStats { return s.stats }

// A single causal analysis and synthesis path serves both modes. The
// optional speaker head consumes the same activation as the denoiser.
type Stream struct {
	ssm                                *ssmStream
	stats                              FrameStats
	profile                            *Profile
	spec                               spectrum
	power, amplitude, fast, slow, gain [64]float32
	past                               [2][64]float32
	started                            bool
	hops                               int
	target, total                      float32
	gpu                                *gpuWorker
}

// A nil profile selects all speech. No enrollment or GPU is required.
func New(profile *Profile, gpu bool) *Stream {
	return NewModel(profile, gpu, false)
}

func NewModel(profile *Profile, gpu, ssm bool) *Stream {
	s := new(Stream)
	if !s.SetProfile(profile) {
		return nil
	}
	s.SelectModel(ssm, gpu)
	return s
}

// SetProfile switches heads between frames. Preserve the overlap window,
// acoustic history and the resident device weights across a live switch.
func (s *Stream) SetProfile(profile *Profile) bool {
	if profile == nil {
		if s.profile != nil && s.ssm != nil {
			s.ssm.condition(nil)
		}
		s.profile = nil
		return true
	}
	if !profile.Valid() {
		return false
	}
	if s.profile != nil && *s.profile == *profile {
		return true
	}
	snapshot := *profile
	if s.ssm != nil {
		s.ssm.condition(&snapshot)
	}
	s.profile = &snapshot
	return true
}

// Match scripts/voice/train.py. Track power and amplitude separately
// to distinguish stationary noise from speech. The first 384 values are
// independent of the user's profile in both modes.
func (s *Stream) features(p [64]float32) (x [640]float32) {
	var sum float32
	for _, v := range p {
		sum += v
	}
	mean := max(sum/64, 1e-12)
	eps := mean * 1e-5
	for i, v := range p {
		a := float32(math.Sqrt(float64(v)))
		if !s.started {
			s.power[i], s.amplitude[i], s.fast[i], s.slow[i] = v, a, a, a
		} else {
			s.power[i] += .07 * (v - s.power[i])
			s.amplitude[i] += .07 * (a - s.amplitude[i])
			s.fast[i] += .25 * (a - s.fast[i])
			s.slow[i] += .025 * (a - s.slow[i])
		}
		x[i] = .25*float32(math.Log(float64(v/mean+1e-5))) + .5
		x[64+i] = max(-2, min(2, .25*float32(math.Log(float64((v+eps)/(s.power[i]+eps))))))
		x[256+i] = 1 - s.amplitude[i]*s.amplitude[i]/(s.power[i]+eps)
		if !s.started {
			s.past[0][i], s.past[1][i] = x[i], x[i]
		}
		x[320+i] = x[i] - s.past[0][i]
		s.past[0][i], s.past[1][i] = s.past[1][i], x[i]
	}
	fast, slow := shape(s.fast), shape(s.slow)
	copy(x[128:], fast[:])
	copy(x[192:], slow[:])
	if p := s.profile; p != nil {
		match := &p.Shape
		if p.Version == 2 {
			j, _ := closest(&fast, p.Templates[:])
			match = &p.Templates[j]
		}
		for i, v := range p.Shape {
			x[384+i] = v
			x[448+i] = fast[i] - v
			x[512+i] = slow[i] - v
			x[576+i] = x[i] - match[i]
		}
	}
	return x
}

// Select one gain per band, never cascade two filters. Keep some residual
// speech even if the speaker estimate is wrong and ease off on clean audio.
func (s *Stream) gains(powers *[64]float32, mask *[128]float32, input *[640]float32) {
	var target, total float32
	for i, p := range powers {
		if s.profile != nil && s.ssm == nil {
			mask[i] = min(mask[i], mask[64+i])
		}
		total += p
		target += p * mask[i] * mask[i]
	}
	s.target += .035 * (target - s.target)
	s.total += .035 * (total - s.total)
	keep := min(1, max(0, (s.target/(s.total+1e-10)-.65)*4))
	// A clean speaker should not be recolored. Fade the complex filter
	// toward a dry signal when little background energy remains. The
	// all-speech target includes every speaker and has a higher prior.
	var confidence float32
	if s.ssm != nil {
		ratio := s.target / (s.total + 1e-10)
		confidence = min(1, max(0, (ratio-.75)/.20))
		if s.profile != nil {
			confidence = min(1, max(0, (ratio-.70)/.18))
		}
	}
	for i := range s.gain {
		g := .085 + .94*mask[i]
		dry := float32(1)
		if s.profile != nil {
			g = .11 + 1.13*mask[i]
			dry = 1.1
		}
		g += keep * mask[i] * mask[i] * (dry - g)
		if s.ssm != nil {
			g += confidence * (dry - g)
			mask[64+i] *= 1 - confidence
		}
		if s.hops > 0 {
			speed := float32(.9)
			if g < s.gain[i] {
				speed = .58
			}
			step := speed * (g - s.gain[i])
			// On a sustained tone, instantaneous bin powers wobble even
			// though the source level has barely changed. Limit gain slew
			// there. Preserve the faster attack for emerging phonemes.
			if s.hops >= 12 && input[256+i] < .20 && input[64+i] < .55 {
				step = min(.095, max(-.095, step))
			}
			g = s.gain[i] + step
		}
		s.gain[i] = g
	}
	s.hops++
}

func (s *Stream) Apply(frame *[2 * hop]float32) {
	for i, v := range frame {
		if !(v >= -1 && v <= 1) {
			if v != v {
				v = 0
			}
			frame[i] = max(-1, min(1, v))
		}
	}
	// Both hops already arrived together. Submit them in one dispatch.
	var inputs [2][640]float32
	var powers [2][64]float32
	var bins [2][size]complex64

	for h := range inputs {
		powers[h] = s.spec.analyze(frame[h*hop:], &bins[h])
		inputs[h] = s.features(powers[h])
		s.started = true
	}
	s.stats.Frames++
	if s.ssm != nil {
		s.applySSM(frame, &inputs, &powers, &bins)
		return
	}
	masks := s.infer(&inputs)
	for h := range masks {
		s.gains(&powers[h], &masks[h], &inputs[h])
		s.spec.synthesize(frame[h*hop:], &bins[h], &s.gain)
	}
}
