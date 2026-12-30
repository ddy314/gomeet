package meeting

import (
	"context"
	"image"
	"image/draw"
	"os"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ddy314/gomeet/internal/capture"
	"github.com/ddy314/gomeet/internal/relay"
	"github.com/ddy314/gomeet/internal/relaytest"
	"github.com/ddy314/gomeet/internal/vcodec"
)

// GOMEET_VIDEO_LATENCY=1 go test -count=1 -v ./internal/meeting -run TestLocalVideoLatency
// Measure from the synthetic capture callback to the first observation of
// remote decoded pixels. The loop includes Pion, SRTP, the loopback relay
// and concurrent voice in both directions, but no display or device IO.
func TestLocalVideoLatency(t *testing.T) {
	if os.Getenv("GOMEET_VIDEO_LATENCY") != "1" {
		t.Skip("opt-in synthetic latency measurement")
	}
	videoLatency(t, relaytest.Start)
}

// Measure the same two synthetic endpoints over a configured private relay.
// Never connect to a network service during ordinary tests.
func TestLiveVideoLatency(t *testing.T) {
	if os.Getenv("GOMEET_PROBE_VIDEO") != "1" {
		t.Skip("opt-in synthetic measurement")
	}
	videoLatency(t, liveEndpoint)
}

func videoLatency(t *testing.T, endpoint func(*testing.T) relay.Endpoint) {
	for _, test := range []struct {
		name    string
		kind    int
		quality Quality
	}{
		{"camera720", camera, FullHD}, {"screen1080", screen, FullHD}, {"screen1440", screen, HighDetail},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := endpoint(t)
			opts := options(test.kind, test.quality, 1, false)
			var timestamps [1024]atomic.Int64
			var produced atomic.Int64
			epoch := time.Now()
			simulate := func(ctx context.Context, emit func(*image.RGBA)) {
				tick := time.NewTicker(time.Second / time.Duration(opts.FPS))
				defer tick.Stop()
				for i := 1; i < len(timestamps); i++ {
					select {
					case <-ctx.Done():
						return
					case <-tick.C:
					}
					// Encode a binary frame number in high contrast blocks to
					// detect skipped frames even across long decoder stalls.
					img := image.NewRGBA(image.Rect(0, 0, opts.Width, opts.Height))
					for bit := range 10 {
						if i&(1<<bit) != 0 {
							draw.Draw(img, image.Rect(bit*64, 0, (bit+1)*64, 64), image.White, image.Point{}, draw.Src)
						}
					}
					x := (i * 24) % (opts.Width - 256)
					draw.Draw(img, image.Rect(x, 128, x+256, opts.Height-128), image.White, image.Point{}, draw.Src)
					timestamps[i].Store(time.Since(epoch).Nanoseconds())
					produced.Store(int64(i))
					emit(img)
				}
			}
			a := start(t, Config{Create: true, Server: server, Name: "A", MicOn: true}, 450, 900, func(s *Session) {
				s.capture = func(ctx context.Context, _ capture.Source, _ int, emit func(*image.RGBA)) error {
					simulate(ctx, emit)
					return ctx.Err()
				}
				s.encode = func(ctx context.Context, o vcodec.Options, frames <-chan *image.RGBA, emit func([]byte)) error {
					if o.Camera {
						// Inject raw frames and bypass the real camera device.
						input := make(chan *image.RGBA, 1)
						frames = input
						go simulate(ctx, func(f *image.RGBA) {
							select {
							case input <- f:
							case <-ctx.Done():
							}
						})
					}
					return vcodec.Encode(ctx, o, frames, emit)
				}
			})
			defer a.stop(t)
			first := a.wait(t, func(s State) bool { return !s.Self.Muted })
			b := start(t, Config{Server: server, Name: "B", Input: first.Invite.Code, MicOn: true}, 900, 450)
			defer b.stop(t)
			a.waitAudio(t)
			b.waitAudio(t)
			if test.kind == camera {
				a.Camera(true)
			} else {
				a.Share(capture.Source{}, test.quality, false)
			}
			var pic *Picture
			b.wait(t, func(s State) bool {
				if len(s.Others) == 1 {
					pic = s.Others[0].Screen
					if test.kind == camera {
						pic = s.Others[0].Camera
					}
				}
				return pic != nil
			})
			deadline := time.Now().Add(8 * time.Second)
			for pic.nv12.Load() == nil && !pic.Failed() && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			if pic.nv12.Load() == nil {
				t.Fatal("no NV12 frame")
			}
			firstFrame := time.Since(epoch) - time.Duration(timestamps[1].Load())
			time.Sleep(500 * time.Millisecond)
			start := time.Now()
			aa, bb := a.heard.Load(), b.heard.Load()
			base := produced.Load()
			prev := pic.AcquireNV12()
			defer func() { prev.Release() }()
			var samples []time.Duration
			for time.Since(start) < 3*time.Second {
				time.Sleep(time.Millisecond)
				frame := pic.AcquireNV12()
				if frame == nil || frame == prev {
					frame.Release()
					continue
				}
				prev.Release()
				prev = frame
				if frame.Width != opts.Width || frame.Height != opts.Height {
					t.Fatalf("unexpected size %dx%d", frame.Width, frame.Height)
				}
				n := 0
				for bit := range 10 {
					if frame.Y[frame.Width*32+bit*64+32] > 128 {
						n |= 1 << bit
					}
				}
				ts := timestamps[n].Load()
				if ts == 0 {
					t.Fatalf("invalid frame tag %d", n)
				}
				samples = append(samples, time.Since(epoch)-time.Duration(ts))
			}
			if len(samples) == 0 {
				t.Fatal("video stalled")
			}
			slices.Sort(samples)
			q := func(p int) time.Duration { return samples[(len(samples)*p-1)/100].Round(time.Microsecond) }
			heardA, heardB := a.heard.Load()-aa, b.heard.Load()-bb
			t.Logf("encoder preference=%s decoder=%s startup=%s observed=%d generated=%d p50=%s p95=%s p99=%s max=%s voice=%d/%d", vcodec.PreferredEncoder(), prev.Decoder, firstFrame, len(samples), produced.Load()-base, q(50), q(95), q(99), q(100), heardA, heardB)
			if min(heardA, heardB) < 135 {
				t.Error("interrupted voice")
			}
		})
	}
}
