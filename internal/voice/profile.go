// Package voice implements a causal, locally conditioned microphone filter.
// A profile contains aggregate spectral statistics, never waveform samples.
package voice

import (
	"encoding/json"
	"errors"
	"math"
)

const examples = 8

type Profile struct {
	Version int         `json:"version"`
	Shape   [64]float32 `json:"shape"`
	// No segment ordering or offsets. Version 1 stores the mean only.
	Templates [examples][64]float32 `json:"templates,omitzero"`
	// Model-specific cache. Older versions ignore it. A new speaker
	// encoder must use a new key and rederive it from the stored spectra.
	Embedding [128]float32 `json:"ssm1,omitzero"`
}

// Avoid padding or truncating malformed arrays. Invalid profiles must not
// prevent the app from loading the user's other settings.
func (p *Profile) UnmarshalJSON(data []byte) error {
	var v struct {
		Version   int             `json:"version"`
		Shape     []*float32      `json:"shape"`
		Templates [][]*float32    `json:"templates"`
		Embedding json.RawMessage `json:"ssm1"`
	}
	*p = Profile{}
	if err := json.Unmarshal(data, &v); err != nil || len(v.Shape) != len(p.Shape) {
		return nil
	}
	copyShape := func(dest *[64]float32, src []*float32) bool {
		if len(src) != len(dest) {
			return false
		}
		for i, x := range src {
			if x == nil {
				return false
			}
			dest[i] = *x
		}
		return true
	}
	if !copyShape(&p.Shape, v.Shape) {
		return nil
	}
	if v.Version == 2 {
		if len(v.Templates) != examples {
			return nil
		}
		for i, row := range v.Templates {
			if !copyShape(&p.Templates[i], row) {
				return nil
			}
		}
	}
	p.Version = v.Version
	var cache []*float32
	if len(v.Embedding) > 0 && json.Unmarshal(v.Embedding, &cache) == nil && len(cache) == len(p.Embedding) {
		for i, x := range cache {
			if x == nil || !(*x >= -32 && *x <= 32) {
				clear(p.Embedding[:])
				break
			}
			p.Embedding[i] = *x
		}
	}
	return nil
}

func validShape(a *[64]float32) bool {
	var energy float32
	for _, x := range a {
		if !(x >= -4 && x <= 4) {
			return false
		}
		energy += x * x
	}
	return energy > .01
}

func (p *Profile) Valid() bool {
	if p == nil || !validShape(&p.Shape) {
		return false
	}
	for _, x := range p.Embedding {
		if !(x >= -32 && x <= 32) {
			return false
		}
	}
	if p.Version == 1 {
		return true
	}
	if p.Version != 2 {
		return false
	}
	for i := range p.Templates {
		if !validShape(&p.Templates[i]) {
			return false
		}
	}
	return true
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

func distance(a, b *[64]float32) float32 {
	var sum float32
	for i, x := range a {
		d := x - b[i]
		sum += d * d
	}
	return sum
}

func closest(x *[64]float32, bank [][64]float32) (int, float32) {
	best, d := 0, float32(math.MaxFloat32)
	for j := range bank {
		if v := distance(x, &bank[j]); v < d {
			best, d = j, v
		}
	}
	return best, d
}

// Cluster short spectral envelopes to cover changes of pitch and vowel
// colour. Store an actual example nearest each centre to match training.
// Only the final medoids and the global average survive enrollment.
func (p *Profile) selectExamples(bank [][64]float32) {
	centres := &p.Templates
	centres[0] = p.Shape
	for j := 1; j < examples; j++ {
		var farthest float32
		centres[j] = p.Shape
		for i := range bank {
			if _, d := closest(&bank[i], centres[:j]); d > farthest {
				farthest, centres[j] = d, bank[i]
			}
		}
	}
	for range 5 {
		var sums [examples][64]float32
		var counts [examples]int
		for i := range bank {
			k, _ := closest(&bank[i], centres[:])
			counts[k]++
			for b, v := range bank[i] {
				sums[k][b] += v
			}
		}
		for j, n := range counts {
			if n != 0 {
				for b, v := range sums[j] {
					centres[j][b] = v / float32(n)
				}
			}
		}
	}
	for i := range centres {
		k, _ := closest(&centres[i], bank)
		centres[i] = bank[k]
	}
}

type Enrollment struct {
	spec                  spectrum
	amp, segment          [64]float32
	bank                  [][64]float32
	active, clipped, hang int
	power, power2         float64
}

// A short periodicity check at 8 kHz rejects steady broadband noise.
// Keep adjacent consonants, but do not count silence toward the duration.
func (e *Enrollment) speech(pcm *[2 * hop]float32) bool {
	var low [2 * hop / 6]float32
	var energy float32
	for i, x := range pcm {
		energy += x * x
		low[i/6] += x
	}
	if !(energy > 2*hop*.0015*.0015 && energy <= 2*hop) {
		e.hang = 0
		return false
	}
	for lag := 18; lag <= 100; lag++ {
		var cross, power float32
		for i, x := range low[lag:] {
			y := low[i]
			cross += x * y
			power += x*x + y*y
		}
		if 2*cross > .48*power && power > 0 {
			e.hang = 6
			return true
		}
	}
	if e.hang > 0 {
		e.hang--
		return true
	}
	return false
}

// Add returns whether this 20 ms frame contributed to the profile.
func (e *Enrollment) Add(pcm *[2 * hop]float32) bool {
	if !e.speech(pcm) {
		clear(e.spec.prev[:])
		return false
	}
	e.active++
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
			a := float32(math.Sqrt(float64(x)))
			e.amp[i] += a
			e.segment[i] += a
			total += float64(x)
		}
		rms := math.Sqrt(2 * total / (size * hop))
		e.power += rms
		e.power2 += rms * rms
	}
	if e.active%24 == 0 {
		e.bank = append(e.bank, shape(e.segment))
		clear(e.segment[:])
	}
	return true
}

func (e *Enrollment) Profile() (*Profile, error) {
	if e.clipped > e.active*2*hop/100 {
		return nil, errors.New("声音有削波，请调低麦克风音量后重录")
	}
	if len(e.bank) < examples {
		return nil, errors.New("有效声音太短，请靠近麦克风连续朗读")
	}
	if e.power2*float64(2*e.active) < 1.06*e.power*e.power {
		return nil, errors.New("未检测到清晰的语音变化，请在安静处重录")
	}
	p := &Profile{Version: 2, Shape: shape(e.amp)}
	p.selectExamples(e.bank)
	if !p.Valid() {
		return nil, errors.New("声音特征异常，请重新录制")
	}
	p.Embedding = p.encodeSpeaker()
	return p, nil
}
