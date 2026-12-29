package meeting

// Seven octave splits at 48 kHz, leaving a low band below about 120 Hz.
// The symmetric filters delay every band by 1+2+...+64 = 127 samples
// (2.65 ms). No extra capture frame or look-ahead queue is needed.
const (
	noiseSplits = 7
	noiseDelay  = 1<<noiseSplits - 1
)

// Bound the noise estimate in narrower speech bands, where the same
// broadband hiss contributes much less power than in the top octave.
var noiseCeiling = [noiseSplits + 1]float32{.012, .008, .005, .0035, .0025, .002, .002, .003}

type noiseReducer struct {
	history [2 * noiseDelay]float32
	bands   [noiseSplits + 1]noiseBand
	voice   float32
}

func (r *noiseReducer) apply(pcm *[frameSize]float32) {
	var work [frameSize + 2*noiseDelay]float32
	copy(work[:], r.history[:])
	copy(work[len(r.history):], pcm[:])
	copy(r.history[:], pcm[frameSize-len(r.history):])
	clear(pcm[:])

	// Undecimated wavelet decomposition. Each pass doubles the spacing
	// of a [1,2,1]/4 smoother and extracts the difference from its input.
	// Center all the differences on the same samples so they sum back
	// to the delayed waveform exactly at unity gain.
	low := work[:]
	var detail [frameSize]float32
	voice := float32(0)
	for band := range noiseSplits {
		step := 1 << band
		margin := (len(low)-frameSize)/2 - step
		copy(detail[:], low[margin+step:])
		if band == 3 {
			// Smooth pitch confidence across frames. A binary pitch
			// decision pumps the gain when weak speech is near threshold.
			confidence := periodicVoice(&detail)
			r.voice += .32 * (confidence - r.voice)
			voice = r.voice
		}
		for i := range len(low) - 2*step {
			low[i] = (low[i] + 2*low[i+step] + low[i+2*step]) * .25
		}
		low = low[:len(low)-2*step]
		for i := range detail {
			detail[i] -= low[margin+i]
		}
		r.bands[band].mix(pcm, detail[:], noiseCeiling[band], voice)
	}
	r.bands[noiseSplits].mix(pcm, low, noiseCeiling[noiseSplits], voice)
	for i, x := range pcm {
		pcm[i] = min(1, max(-1, x))
	}
}

type noiseBand struct {
	smoothed, minimum, previous float32
	floor, gain                 float32
	frames                      int
}

func (b *noiseBand) mix(dst *[frameSize]float32, band []float32, ceiling, voice float32) {
	var power float32
	for _, x := range band {
		power += x * x
	}
	power /= frameSize
	if power == 0 {
		// Devices may deliver all-zero frames while opening.
		return
	}

	// Estimate stationary noise from the minimum smoothed power over
	// the current and preceding 800 ms blocks. Let the estimate rise
	// slowly, even on startup, so speech can begin on the first frame.
	if b.gain == 0 {
		b.gain = 1
		b.smoothed = power
		b.minimum, b.previous = power, power
	}
	b.smoothed += .4 * (power - b.smoothed)
	if b.frames == 40 {
		b.previous, b.minimum = b.minimum, b.smoothed
		b.frames = 0
	}
	b.frames++
	b.minimum = min(b.minimum, b.smoothed)
	estimate := min(b.previous, b.minimum, ceiling*ceiling)
	b.floor = min(estimate, b.floor+.07*(estimate-b.floor))

	// Soft spectral subtraction with a -14 dB residual instead of
	// muting a band. Open over 1 ms to preserve consonants, and ease
	// back into attenuation over several frames between syllables.
	target := max(.2, 1-1.25*b.floor/(power+1e-12))
	target = max(.2+.65*voice, target)
	ramp := sampleRate / 1000
	if target < b.gain {
		target = b.gain + .25*(target-b.gain)
		ramp = frameSize
	}
	delta := (target - b.gain) / float32(ramp)
	for i, x := range band {
		dst[i] += x * (b.gain + float32(min(i+1, ramp))*delta)
	}
	b.gain = target
}

// Search the already low-passed signal for a repeating pitch at 80–380 Hz.
// A first difference reduces the influence of low-frequency fan rumble.
func periodicVoice(low *[frameSize]float32) float32 {
	var peak float32
	const stride = 6
	var diff [frameSize/stride - 1]float32
	for i := range diff {
		diff[i] = low[(i+1)*stride] - low[i*stride]
	}
	for lag := sampleRate / stride / 380; lag <= sampleRate/stride/80; lag++ {
		var cross, power float32
		for i, y := range diff[lag:] {
			x := diff[i]
			cross += x * y
			power += x*x + y*y
		}
		if power > 0 {
			peak = max(peak, 2*cross/power)
		}
	}
	return min(1, max(0, (peak-.4)/.32))
}
