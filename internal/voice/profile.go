// Package voice implements a causal, locally conditioned microphone filter.
// A profile contains aggregate spectral statistics, never waveform samples.
package voice

import (
	"encoding/json"
	"errors"
	"math"
)

type Profile struct {
	Version int         `json:"version"`
	Shape   [64]float32 `json:"shape"`
}

// encoding/json pads short arrays and truncates long ones. Neither is a
// valid feature vector. Ignore invalid profiles without losing other settings.
func (p *Profile) UnmarshalJSON(data []byte) error {
	var v struct {
		Version int       `json:"version"`
		Shape   []float32 `json:"shape"`
	}
	*p = Profile{}
	if err := json.Unmarshal(data, &v); err != nil || len(v.Shape) != len(p.Shape) {
		return nil
	}
	p.Version = v.Version
	copy(p.Shape[:], v.Shape)
	return nil
}

func (p *Profile) Valid() bool {
	if p == nil || p.Version != 1 {
		return false
	}
	var energy float32
	for _, x := range p.Shape {
		if !(x >= -4 && x <= 4) {
			return false
		}
		energy += x * x
	}
	return energy > .01
}

func shape(amp [64]float32) [64]float32 {
	var sum float32
	for _, x := range amp {
		sum += x
	}
	scale := 1 / max(sum/64, 1e-12)
	for i, x := range amp {
		amp[i] = .5 * float32(math.Log(float64(x*scale+.001)))
	}
	return amp
}

type Enrollment struct {
	spec                    spectrum
	amp                     [64]float32
	frames, active, clipped int
	power, power2           float64
}

func (e *Enrollment) Add(pcm *[2 * hop]float32) {
	for _, x := range pcm {
		if x >= .995 || x <= -.995 {
			e.clipped++
		}
	}
	for start := 0; start < len(pcm); start += hop {
		var bins [size]complex64
		p := e.spec.analyze(pcm[start:], &bins)
		var total float64
		for i, x := range p {
			e.amp[i] += float32(math.Sqrt(float64(x)))
			total += float64(x)
		}
		// Convert one-sided FFT power back to window-normalized RMS.
		rms := math.Sqrt(2 * total / (size * hop))
		e.frames++
		if rms > .0015 {
			e.active++
		}
		e.power += rms
		e.power2 += rms * rms
	}
}

func (e *Enrollment) Profile() (*Profile, error) {
	if e.clipped > e.frames*hop/100 {
		return nil, errors.New("声音有削波，请调低麦克风音量后重录")
	}
	if e.active < 180 {
		return nil, errors.New("有效声音太短，请靠近麦克风连续朗读")
	}
	// Reject steady tones, stationary noise and a single loud impulse.
	if e.power2*float64(e.frames) < 1.06*e.power*e.power {
		return nil, errors.New("未检测到清晰的语音变化，请在安静处重录")
	}
	p := &Profile{Version: 1, Shape: shape(e.amp)}
	if !p.Valid() {
		return nil, errors.New("声音特征异常，请重新录制")
	}
	return p, nil
}
