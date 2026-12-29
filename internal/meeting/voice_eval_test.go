package meeting

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	"github.com/ddy314/gomeet/internal/voice"
)

// Optional offline evaluation. No device, connection or user profile.
// The evaluation interval is identical to the original small model's.
// Both new enrollments use a disjoint section, with the short enrollment
// a strict prefix of the long one. Count only accepted speech frames.
func readSpeech(t *testing.T, path string) []float32 {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	x := make([]float32, len(data)/4)
	for i := range x {
		x[i] = math.Float32frombits(binary.LittleEndian.Uint32(data[4*i:]))
	}
	return x
}

func TestHeldOutVoice(t *testing.T) {
	dir := os.Getenv("GOMEET_VOICE_EVAL")
	if dir == "" {
		t.Skip("see scripts/voice")
	}
	model := os.Getenv("GOMEET_VOICE_MODEL")
	if model != "ssm" && model != "stable" && model != "" {
		t.Fatal("unknown model")
	}
	t.Log("SSM:", model == "ssm")
	files, _ := filepath.Glob(filepath.Join(dir, "*.pcm"))
	n := len(files)
	if n != 8 && n != 40 {
		t.Fatal("expected 8 validation or 40 test speakers")
	}
	clips := make([][]float32, n)
	short, long := make([]*voice.Profile, n), make([]*voice.Profile, n)
	for i := range clips {
		prefix := filepath.Join(dir, fmt.Sprint(i))
		clip := readSpeech(t, prefix+".pcm")
		if len(clip) != 19*sampleRate {
			t.Fatal("invalid test clip")
		}
		clips[i] = clip[11*sampleRate:]
		matchLevel(clips[i])
		wave := readSpeech(t, prefix+".enroll")
		var e voice.Enrollment
		valid := 0
		for k := 0; k+frameSize <= len(wave); k += frameSize {
			if !e.Add((*[frameSize]float32)(wave[k:])) {
				continue
			}
			valid++
			if valid == 50*EnrollMinimum {
				var err error
				short[i], err = e.Profile()
				if err != nil {
					t.Fatalf("short enrollment %d: %v", i, err)
				}
			}
			if valid == 50*EnrollTarget {
				break
			}
		}
		var err error
		long[i], err = e.Profile()
		if err != nil || valid != 50*EnrollTarget {
			t.Fatalf("long enrollment %d: %.2fs %v", i, float64(valid)/50, err)
		}
	}

	type trial struct {
		label string
		i, j  int
		bg    []float32
	}
	var trials []trial
	rng := rand.New(rand.NewPCG(33, 71))
	for i, x := range clips {
		hiss := make([]float32, len(x))
		for j := range hiss {
			hiss[j] = float32(rng.NormFloat64() + 1.8*math.Sin(2*math.Pi*119*float64(j)/sampleRate))
		}
		matchLevel(hiss)
		trials = append(trials, trial{"clean", i, (i + 1) % n, nil}, trial{"noise", i, (i + 1) % n, hiss})
		for j, y := range clips {
			if i != j && (n == 8 || (i+1)%n == j || (j+1)%n == i) {
				trials = append(trials, trial{"other talker", i, j, y})
			}
		}
	}
	type results struct {
		n, beatsGeneric, beatsWrong, beatsShort int
		raw, generic, short, long, wrong        float64
	}
	// Parallelize independent synthetic streams, retaining the original
	// deterministic accumulation order. Timing is measured separately.
	type score struct{ raw, generic, short, long, wrong float64 }
	scores := make([]score, len(trials))
	jobs := make(chan int)
	var wg sync.WaitGroup
	for range min(8, runtime.GOMAXPROCS(0)) {
		wg.Go(func() {
			for index := range jobs {
				tc := trials[index]
				i := tc.i
				mix := append([]float32{}, clips[i]...)
				for k, v := range tc.bg {
					mix[k] += v
				}
				filter := func(p *voice.Profile) float64 {
					m := microphone{input: new(gain)}
					m.configure(Audio{VoiceSSM: model == "ssm", VoiceEnabled: p != nil, Voice: p})
					out := append([]float32{}, mix...)
					for k := 0; k < len(out); k += frameSize {
						m.processInput((*[frameSize]float32)(out[k:]))
					}
					m.closeStream()
					return scoreVoice(clips[i], out, voice.Delay)
				}
				scores[index] = score{scoreVoice(clips[i], mix, 0), filter(nil), filter(short[i]), filter(long[i]), filter(long[tc.j])}
			}
		})
	}
	for i := range trials {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	stats := make(map[string]*results)
	for index, tc := range trials {
		r := stats[tc.label]
		if r == nil {
			r = new(results)
			stats[tc.label] = r
		}
		v := scores[index]
		g, a, b, w := v.generic, v.short, v.long, v.wrong
		r.n++
		r.raw += v.raw
		r.generic += g
		r.short += a
		r.long += b
		r.wrong += w
		if b > g {
			r.beatsGeneric++
		}
		if b > w {
			r.beatsWrong++
		}
		if b > a {
			r.beatsShort++
		}
	}
	for _, label := range []string{"clean", "noise", "other talker"} {
		v := stats[label]
		n := float64(v.n)
		t.Logf("%s (n=%d) SI-SDR dB: raw %.2f, generic %.2f, 8s %.2f, 60s %.2f, wrong %.2f; 60s beats generic %d, wrong %d, short %d", label, v.n, v.raw/n, v.generic/n, v.short/n, v.long/n, v.wrong/n, v.beatsGeneric, v.beatsWrong, v.beatsShort)
	}
	speech, noise := stats["other talker"], stats["noise"]
	if !(speech.long > speech.wrong && speech.long > speech.generic && noise.generic > noise.raw && noise.long > noise.raw) {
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

func scoreVoice(clean, y []float32, delay int) float64 {
	var xx, xy, yy float64
	for k, v := range clean[sampleRate/4 : len(clean)-frameSize] {
		a, b := float64(v), float64(y[k+sampleRate/4+delay])
		xx += a * a
		xy += a * b
		yy += b * b
	}
	target := xy * xy / xx
	return 10 * math.Log10(target/max(1e-10, yy-target))
}
