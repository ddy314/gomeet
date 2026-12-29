package meeting

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"

	"github.com/ddy314/gomeet/internal/voice"
)

// This optional benchmark uses distinct enrollment / test speech from
// speakers excluded by train.py. No microphone, network or stored profile.
func TestHeldOutVoice(t *testing.T) {
	dir := os.Getenv("GOMEET_VOICE_EVAL")
	if dir == "" {
		t.Skip("see scripts/voice")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.pcm"))
	n := len(files)
	if n != 8 && n != 40 {
		t.Fatal("expected 8 validation or 40 test speakers")
	}
	clips := make([][]float32, n)
	profiles := make([]*voice.Profile, n)
	for i := range clips {
		data, err := os.ReadFile(filepath.Join(dir, fmt.Sprintf("%d.pcm", i)))
		if err != nil {
			t.Fatal(err)
		}
		raw := make([]float32, 19*sampleRate)
		if len(data) != 4*len(raw) {
			t.Fatal("invalid test clip")
		}
		for k := range raw {
			raw[k] = math.Float32frombits(binary.LittleEndian.Uint32(data[4*k:]))
		}
		var e voice.Enrollment
		for k := 0; k < 8*sampleRate; k += frameSize {
			e.Add((*[frameSize]float32)(raw[k:]))
		}
		profiles[i], err = e.Profile()
		if err != nil {
			t.Fatalf("clip %d: %v", i, err)
		}
		clips[i] = raw[11*sampleRate:]
		matchLevel(clips[i])
	}
	var noise, speech, clean evaluation
	rng := rand.New(rand.NewPCG(33, 71))
	for i, x := range clips {
		hiss := make([]float32, len(x))
		for j := range hiss {
			hiss[j] = float32(rng.NormFloat64() + 1.8*math.Sin(2*math.Pi*119*float64(j)/sampleRate))
		}
		matchLevel(hiss)
		clean.measure(x, nil, profiles[i], profiles[(i+1)%n])
		noise.measure(x, hiss, profiles[i], profiles[(i+1)%n])
		for j, y := range clips {
			// All ordered validation pairs. On the untouched test split use
			// both directions with each immediate neighbour in sorted order.
			if i != j && (n == 8 || (i+1)%n == j || (j+1)%n == i) {
				speech.measure(x, y, profiles[i], profiles[j])
			}
		}
	}
	for label, v := range map[string]evaluation{"clean": clean, "noise": noise, "competing speaker": speech} {
		n := float64(v.n)
		t.Logf("%s (n=%d): SI-SDR dB raw %.2f, traditional %.2f, personalized+traditional %.2f, other enrollment+traditional %.2f; own beats other %d/%d; beats traditional %d/%d; mean target gain %.2f dB", label, v.n, v.raw/n, v.old/n, v.own/n, v.other/n, v.wins, v.n, v.improved, v.n, v.gain/n)
	}
	if speech.own <= speech.other || speech.own <= speech.old || noise.own <= noise.old {
		t.Fatal("mean SI-SDR did not improve")
	}
}

func matchLevel(x []float32) {
	var sum float64
	for _, v := range x {
		sum += float64(v * v)
	}
	f := float32(.04 / math.Sqrt(sum/float64(len(x))))
	for i := range x {
		x[i] *= f
	}
}

type evaluation struct {
	n, wins, improved          int
	raw, old, own, other, gain float64
}

func (e *evaluation) measure(clean, bg []float32, own, other *voice.Profile) {
	mix := append([]float32{}, clean...)
	for i, v := range bg {
		mix[i] += v
	}
	score := func(y []float32, delay int) (float64, float64) {
		var xx, xy, yy float64
		for k, v := range clean[sampleRate/4 : len(clean)-frameSize] {
			a, b := float64(v), float64(y[k+sampleRate/4+delay])
			xx += a * a
			xy += a * b
			yy += b * b
		}
		target := xy * xy / xx
		return 10 * math.Log10(target/max(1e-10, yy-target)), 20 * math.Log10(math.Abs(xy/xx))
	}
	filter := func(profile *voice.Profile) (float64, float64) {
		m := microphone{input: new(gain)}
		m.configure(Audio{Voice: profile, VoiceEnabled: profile != nil})
		out := append([]float32{}, mix...)
		for k := 0; k < len(out); k += frameSize {
			m.processInput((*[frameSize]float32)(out[k:]))
		}
		delay := noiseDelay
		if profile != nil {
			delay += frameSize / 2
		}
		return score(out, delay)
	}
	raw, _ := score(mix, 0)
	old, _ := filter(nil)
	a, g := filter(own)
	b, _ := filter(other)
	e.raw += raw
	e.old += old
	e.own += a
	e.other += b
	e.gain += g
	e.n++
	if a > old {
		e.improved++
	}
	if a > b {
		e.wins++
	}
}
