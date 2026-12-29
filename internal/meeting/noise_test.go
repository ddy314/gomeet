package meeting

import (
	"math"
	"math/rand/v2"
	"testing"

	"github.com/ddy314/gomeet/internal/voice"
)

// Compare against a known clean signal, accounting for filter delay. Lower
// output volume alone must not improve the result during voiced frames.
func TestNoiseReduction(t *testing.T) {
	const (
		onset  = sampleRate
		length = 2 * sampleRate
	)
	rng := rand.New(rand.NewPCG(42, 5))
	clean := make([]float64, length)
	noisy := make([]float64, length)
	for i := range noisy {
		phase := 2 * math.Pi * float64(i) / sampleRate
		if i >= onset {
			// Synthetic voiced sound with pitch variation and a quiet onset.
			p := 172*phase + 2*math.Sin(3*phase)
			a := .032 + .022*math.Sin(4*phase-math.Pi/2)
			clean[i] = a * (math.Sin(p) + .65*math.Sin(3*p) + .3*math.Sin(9*p) + .2*math.Sin(15*p))
		}
		noisy[i] = clean[i] + .008*rng.NormFloat64() + .004*math.Sin(110*phase)
	}
	mic := microphone{input: new(gain)}
	var frame [frameSize]float32
	mic.processInput(&frame) // capture may start with digital silence
	var before, after, correlation, energy [3]float64
	for start := 0; start < length; start += frameSize {
		for i := range frame {
			frame[i] = float32(noisy[start+i])
		}
		mic.processInput(&frame)
		for i, v := range frame {
			n := start + i - voice.Delay
			if n < onset/2 {
				continue
			}
			segment := 0
			if n >= onset+frameSize {
				segment = 2
			} else if n >= onset {
				segment = 1
			}
			x := clean[n]
			before[segment] += (noisy[n] - x) * (noisy[n] - x)
			after[segment] += (float64(v) - x) * (float64(v) - x)
			correlation[segment] += float64(v) * x
			energy[segment] += x * x
		}
	}
	for i, name := range []string{"noise only", "quiet onset", "voiced"} {
		db := 10 * math.Log10(before[i]/after[i])
		t.Logf("%s: error power reduced %.2f dB", name, db)
		if !(db >= []float64{8, 0, 2}[i]) {
			t.Errorf("insufficient reduction in %s", name)
		}
		if i > 0 {
			gain := correlation[i] / energy[i]
			t.Logf("%s: signal gain %.3f", name, gain)
			if !(gain >= .8 && gain <= 1.05) {
				t.Errorf("signal gain in %s out of range", name)
			}
		}
	}
}

func TestNoiseBypass(t *testing.T) {
	mic := microphone{input: new(gain)}
	var frame [frameSize]float32
	frame[frameSize-1] = .5
	mic.processInput(&frame)
	mic.configure(Audio{NoiseDisabled: true})
	for i := range frame {
		frame[i] = float32(i)/frameSize - .5
	}
	want := frame
	mic.processInput(&frame)
	if frame != want {
		t.Fatal("bypass changed the input")
	}
	mic.configure(Audio{})
	clear(frame[:])
	mic.processInput(&frame)
	if frame != [frameSize]float32{} {
		t.Fatal("re-enabling leaked stale audio")
	}
}

func BenchmarkNoiseReduction(b *testing.B) {
	mic := microphone{input: new(gain)}
	var input [frameSize]float32
	rng := rand.New(rand.NewPCG(13, 17))
	for i := range input {
		input[i] = .01 * rng.Float32()
	}
	b.ReportAllocs()
	for b.Loop() {
		frame := input
		mic.processInput(&frame)
	}
}

func TestNoiseVoiceAtStartup(t *testing.T) {
	mic := microphone{input: new(gain)}
	var frame [frameSize]float32
	for f := 0; f < 40; f++ {
		var before, after float64
		for i := range frame {
			p := 2 * math.Pi * 170 * float64(f*frameSize+i) / sampleRate
			x := .009 * (math.Sin(p) + .55*math.Sin(3*p) + .25*math.Sin(6*p))
			frame[i] = float32(x)
			if i < frameSize-voice.Delay || f > 0 {
				before += x * x
			}
		}
		mic.processInput(&frame)
		for _, v := range frame {
			after += float64(v * v)
		}
		if gain := math.Sqrt(after / before); !(gain > .78 && gain < 1.1) {
			t.Fatalf("sustained quiet harmonic signal at frame %d: gain %.3f", f, gain)
		}
	}
}
