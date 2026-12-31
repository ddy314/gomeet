package meeting

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"image"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/ddy314/gomeet/internal/capture"
	"github.com/ddy314/gomeet/internal/relay"
	"github.com/ddy314/gomeet/internal/relaytest"
	"github.com/ddy314/gomeet/internal/vcodec"
	"github.com/egoist/mygo/plugins/audiocapture"
)

// A 2x boost on one audible source should have the same soft knee as
// a 2x master. Mix before limiting so opposite signals can cancel and a
// compensating master attenuation can restore the original samples.
func TestReceiveBoost(t *testing.T) {
	s := New()
	v, c := audiocapture.NewRingBuffer(64), audiocapture.NewRingBuffer(64)
	s.mixer.feeds = map[*speaker]*audiocapture.RingBuffer{{}: v, {computerSound: true}: c}
	render := func(voices, shared, master int, speech, sound float32) float32 {
		t.Helper()
		s.SetLevels(Levels{Voices: AtPercent(voices), Shared: AtPercent(shared), Output: AtPercent(master)})
		v.Write([]float32{speech})
		c.Write([]float32{sound})
		var pcm [4]byte
		s.mixer.render(nil, pcm[:], nil, 1)
		return math.Float32frombits(binary.LittleEndian.Uint32(pcm[:]))
	}
	for _, x := range []float32{.25, .5, .75, .9375, 1, -.5, -.75, -1} {
		want := render(100, 100, 200, x, 0)
		if want <= -1 || want >= 1 {
			t.Fatalf("master hard-clipped %g", x)
		}
		if got := render(200, 100, 100, x, 0); got != want {
			t.Fatalf("voice boost at %g: got %g want %g", x, got, want)
		}
		if got := render(100, 200, 100, 0, x); got != want {
			t.Fatalf("shared boost at %g: got %g want %g", x, got, want)
		}
		if got := render(200, 200, 100, x/2, x/2); got != want {
			t.Fatalf("boosted sum at %g: got %g want %g", x, got, want)
		}
		if got := render(200, 100, 50, x, 0); got != x {
			t.Fatalf("attenuated twice at %g: %g", x, got)
		}
		if got := render(200, 100, 100, 0, x); got != x {
			t.Fatalf("silent voice affected shared at %g: %g", x, got)
		}
		if got := render(100, 200, 100, x, 0); got != x {
			t.Fatalf("silent shared affected voice at %g: %g", x, got)
		}
		if got := render(200, 100, 100, x/2, -x); got != 0 {
			t.Fatalf("failed to cancel at %g: %g", x, got)
		}
	}
}

func TestLegacyReceiveLevels(t *testing.T) {
	const old = `{"inputOffset":50,"outputOffset":-25}`
	var levels Levels
	if err := json.Unmarshal([]byte(old), &levels); err != nil {
		t.Fatal(err)
	}
	if levels.Voices.Percent() != 100 || levels.Shared.Percent() != 100 || levels.Input.Percent() != 150 || levels.Output.Percent() != 75 {
		t.Fatalf("legacy levels %+v", levels)
	}
	if saved, err := json.Marshal(levels); err != nil || string(saved) != old {
		t.Fatalf("unexpected old settings round trip: %s %v", saved, err)
	}
	s := New()
	s.SetLevels(levels)
	levels.Voices, levels.Shared = AtPercent(0), AtPercent(200)
	s.SetLevels(levels)
	samples := []float32{.25, -.25}
	s.input.apply(samples)
	if samples[0] != .375 || samples[1] != -.375 || s.mixer.output.factor() != .75 {
		t.Fatalf("playback controls affected existing gains: %v %g", samples, s.mixer.output.factor())
	}
}

func TestReceiveBalance(t *testing.T)     { testReceiveBalance(t, relaytest.Start(t)) }
func TestLiveReceiveBalance(t *testing.T) { testReceiveBalance(t, liveEndpoint(t)) }

// Follow two distinct tones through the negotiated tracks and Opus decoders
// to the actual output callback. The mixer has no physical device attached.
func testReceiveBalance(t *testing.T, server relay.Endpoint) {
	if !vcodec.Available() {
		t.Skip("requires video components")
	}
	a := start(t, Config{Create: true, Server: server, Name: "A", MicOn: true, Audio: Audio{NoiseDisabled: true}}, 450, 900, func(s *Session) {
		s.loopback = computerTone
		s.capture = func(ctx context.Context, _ capture.Source, fps int, emit func(*image.RGBA)) error {
			paintFrames(ctx, fps, image.Pt(1280, 720), false, emit)
			return ctx.Err()
		}
	})
	defer a.stop(t)
	first := a.wait(t, func(s State) bool { return !s.Self.Muted })
	output := New()
	b := start(t, Config{Server: server, Name: "B", Input: first.Invite.Code, MicOn: true}, 900, 450, func(s *Session) {
		s.play = output.mixer.play
	})
	defer b.stop(t)
	a.waitAudio(t)
	a.Share(capture.Source{}, Smooth, true)
	b.wait(t, func(s State) bool { return len(s.Others) == 1 && s.Others[0].ComputerSound })
	tick := time.NewTicker(frameTime)
	defer tick.Stop()
	measure := func(voices, shared int) [2]float64 {
		output.SetLevels(Levels{Voices: AtPercent(voices), Shared: AtPercent(shared)})
		var amplitudes [2][]float64
		var buf [frameSize * 4]byte
		for range 24 {
			<-tick.C
			output.mixer.render(nil, buf[:], nil, frameSize)
			for j, hz := range []float64{450, 750} {
				var re, im float64
				for i := range frameSize {
					sn, cs := math.Sincos(2 * math.Pi * hz * float64(i) / sampleRate)
					x := float64(math.Float32frombits(binary.LittleEndian.Uint32(buf[i*4:])))
					re += x * cs
					im += x * sn
				}
				amplitudes[j] = append(amplitudes[j], 2*math.Hypot(re, im)/frameSize)
			}
		}
		for _, values := range amplitudes {
			slices.Sort(values)
		}
		got := [2]float64{amplitudes[0][12], amplitudes[1][12]}
		t.Logf("voice=%d%% shared=%d%%, output carriers=%.4f/%.4f", voices, shared, got[0], got[1])
		return got
	}
	// Warm up both decoders, then listen to each source in isolation.
	measure(100, 100)
	voice, sound := measure(100, 0), measure(0, 100)
	if voice[0] < .05 || sound[1] < .05 || voice[1] > .02 || sound[0] > .02 {
		t.Fatal("tracks not isolated")
	}
	both := measure(60, 150)
	if math.Abs(both[0]/voice[0]-.60) > .12 || math.Abs(both[1]/sound[1]-1.50) > .18 {
		t.Fatal("incorrect receive balance")
	}
	a.waitAudio(t)
}
