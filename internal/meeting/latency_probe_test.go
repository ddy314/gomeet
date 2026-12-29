package meeting

import (
	"context"
	"fmt"
	"image"
	"math"
	"os"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ddy314/gomeet/internal/capture"
	"github.com/egoist/mygo/plugins/audiocapture"
)

// One process supplies both endpoints and one monotonic clock. Rotate
// through distinct carriers so a gap cannot pair a late tone to its
// immediate successor. Start timing when the source delivers samples.
type markedInput struct {
	audiocapture.Stream
	times *[8]atomic.Pointer[time.Time]
	pos   int
}

func (c *markedInput) Read(dst []float32) (int, error) {
	n, err := c.Stream.Read(dst)
	const markerSamples = 10 * frameSize
	for i := 0; i < n; i++ {
		m := c.pos / markerSamples % len(c.times)
		if c.pos%markerSamples == 0 {
			now := time.Now()
			c.times[m].Store(&now)
		}
		dst[i] = float32(.18 * math.Sin(2*math.Pi*float64((m+3)*150)*float64(c.pos)/sampleRate))
		c.pos++
	}
	return n, err
}

// Opt in with GOMEET_PROBE_PLAYOUT=1 and a private GOMEET_LIVE_PROFILE.
// Synthetic input to returned remote PCM, excluding the physical devices.
// Noise reduction is off to isolate the transport and decoder.
func TestLivePlayoutLatency(t *testing.T) {
	if os.Getenv("GOMEET_PROBE_PLAYOUT") != "1" {
		t.Skip("opt-in synthetic measurement")
	}
	server := liveEndpoint(t)
	for _, share := range []bool{false, true} {
		t.Run(fmt.Sprintf("share=%t", share), func(t *testing.T) {
			var stamps [8]atomic.Pointer[time.Time]
			timings := make(chan time.Duration, 128)
			a := start(t, Config{Server: server, Create: true, Name: "Probe A", MicOn: true, Audio: Audio{NoiseDisabled: true}}, 450, 900, func(s *Session) {
				src := audiocapture.NewToneBackend(450, .1, audiocapture.Format{SampleRate: sampleRate, Channels: 1}, 0, true)
				s.backend = audiocapture.NewFakeBackend(nil, func(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
					stream, err := src.Open(req)
					if err != nil {
						return nil, err
					}
					return &markedInput{Stream: stream, times: &stamps}, nil
				})
				s.capture = func(ctx context.Context, _ capture.Source, fps int, emit func(*image.RGBA)) error {
					paintFrames(ctx, fps, image.Pt(1920, 1080), false, emit)
					return ctx.Err()
				}
			})
			defer a.stop(t)
			first := a.wait(t, func(st State) bool { return !st.Self.Muted })
			b := start(t, Config{Server: server, Name: "Probe B", Input: first.Invite.Code, MicOn: true}, 900, 450, func(s *Session) {
				s.play = func(_ context.Context, sp *speaker) {
					var pcm [frameSize]float32
					last := -1
					for {
						n, err := sp.Read(pcm[:])
						if err != nil {
							return
						}
						end := time.Now()
						id, peak := -1, .04*float64(n)
						for j := range stamps {
							var re, im float64
							for k, x := range pcm[:n] {
								sn, cs := math.Sincos(2 * math.Pi * float64((j+3)*150) * float64(k) / sampleRate)
								re += cs * float64(x)
								im += sn * float64(x)
							}
							if v := math.Hypot(re, im); v > peak {
								id = j
								peak = v
							}
						}
						if id < 0 || id == last {
							continue
						}
						last = id
						if ts := stamps[id].Load(); ts != nil && ts.Before(end) {
							select {
							case timings <- end.Sub(*ts):
							default:
							}
						}
					}
				}
			})
			defer b.stop(t)
			a.waitAudio(t)
			if share {
				a.Share(capture.Source{}, FullHD, false)
				st := b.wait(t, func(st State) bool { return len(st.Others) == 1 && st.Others[0].Screen != nil })
				waitFrame(t, st.Others[0].Screen, false)
			}
			time.Sleep(time.Second)
			for len(timings) > 0 {
				<-timings
			}
			var times []time.Duration
			due := time.NewTimer(9 * time.Second)
			defer due.Stop()
			for len(times) < 40 {
				select {
				case d := <-timings:
					times = append(times, d)
				case <-due.C:
					t.Fatalf("heard only %d of 40 markers", len(times))
				}
			}
			slices.Sort(times)
			t.Logf("markers=%d capture to decoded PCM p50=%s p95=%s max=%s", len(times), times[19], times[37], times[39])
		})
	}
}
