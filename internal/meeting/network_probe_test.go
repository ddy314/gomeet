package meeting

import (
	"context"
	"encoding/binary"
	"image"
	"image/color"
	"image/draw"
	"math/rand/v2"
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

// Two synthetic endpoints on the same clock. Drop 2 of every 25 voice
// datagrams before QUIC, after SRTP. Optional serialization delay affects
// only the video writer, never the user's actual network configuration.
func TestLiveNetworkTrace(t *testing.T) {
	if os.Getenv("GOMEET_NETWORK_TRACE") != "1" {
		t.Skip("opt-in relay test")
	}
	testNetworkTrace(t, liveEndpoint(t))
}

func TestLocalNetworkTrace(t *testing.T) {
	if os.Getenv("GOMEET_NETWORK_TRACE") != "1" {
		t.Skip("opt-in local trace")
	}
	testNetworkTrace(t, relaytest.Start(t))
}

func testNetworkTrace(t *testing.T, server relay.Endpoint) {
	for _, limited := range []bool{false, true} {
		name := "loss"
		if limited {
			name = "video_limit"
		}
		t.Run(name, func(t *testing.T) {
			var armed atomic.Bool
			var sent, drops, replies, grams, records, bytesOut, deep atomic.Int32
			var times [65536]atomic.Int64
			var stamps [1024]atomic.Int64
			var widths atomic.Int32
			epoch := time.Now()
			a := start(t, Config{Server: server, Create: true, Name: "A", MicOn: true, Audio: Audio{NoiseDisabled: true}}, 450, 900, func(s *Session) {
				s.capture = func(ctx context.Context, _ capture.Source, fps int, emit func(*image.RGBA)) error {
					img := image.NewRGBA(image.Rect(0, 0, 1920, 1080))
					noise := make([]*image.RGBA, 6)
					rng := rand.New(rand.NewPCG(4242, 1))
					for i := range noise {
						f := image.NewRGBA(image.Rect(0, 0, 464, 272))
						for j := 0; j < len(f.Pix); j += 4 {
							binary.LittleEndian.PutUint32(f.Pix[j:], rng.Uint32()|0xff000000)
						}
						noise[i] = f
					}
					tick := time.NewTicker(time.Second / time.Duration(fps))
					defer tick.Stop()
					for i := 1; ; i++ {
						select {
						case <-ctx.Done():
							return ctx.Err()
						case <-tick.C:
						}
						frame := image.NewRGBA(img.Rect)
						for bit := range 10 {
							if i&(1<<bit) != 0 {
								draw.Draw(frame, image.Rect(bit*96, 0, (bit+1)*96, 96), image.White, image.Point{}, draw.Src)
							}
						}
						x := i * 23 % 1400
						draw.Draw(frame, image.Rect(x, 200, x+464, 472), image.NewUniform(color.RGBA{230, 65, 65, 255}), image.Point{}, draw.Src)
						if limited {
							draw.Draw(frame, image.Rect(x, 200, x+464, 472), noise[i%6], image.Point{}, draw.Src)
						}
						stamps[i%1024].Store(time.Since(epoch).Nanoseconds())
						emit(frame)
					}
				}
				s.encode = func(ctx context.Context, o vcodec.Options, in <-chan *image.RGBA, emit func([]byte)) error {
					widths.Store(int32(o.Width))
					t.Logf("encoder at %.1fs: %d x %d @ %d, rate=%d", time.Since(epoch).Seconds(), o.Width, o.Height, o.FPS, o.Bitrate)
					return vcodec.Encode(ctx, o, in, emit)
				}
				s.writeMedia = func(c *relay.Conn, m message) error {
					b := m.Packet
					if len(b) >= 4 && armed.Load() {
						switch string(b[:4]) {
						case voiceData:
							var seq uint16
							count := 0
							for v := b[voiceHeader:]; len(v) > 2; {
								n := int(binary.BigEndian.Uint16(v))
								if n < 12 || n+2 > len(v) {
									break
								}
								seq = sequence(v[2:])
								count++
								v = v[n+2:]
							}
							times[seq].Store(time.Since(epoch).Nanoseconds())
							if count >= 3 {
								deep.Add(1)
							}
							n := sent.Add(1) % 25
							if !limited && (n == 9 || n == 10) {
								drops.Add(1)
								return nil
							}
						case voiceRetry:
							replies.Add(1)
						case bundleHeader, "\xf9GD3":
							records.Add(1)
							bytesOut.Add(int32(len(b)))
							if len(b) < reliableMinimum {
								grams.Add(1)
							}
							if limited {
								time.Sleep(time.Duration(len(b)) * 8 * time.Second / 2400000)
							}
						}
					}
					return c.Send(m)
				}
			})
			defer a.stop(t)
			st := a.wait(t, func(s State) bool { return !s.Self.Muted })
			type event struct {
				seq uint16
				plc bool
				at  time.Duration
			}
			out := make(chan event, 1024)
			b := start(t, Config{Server: server, Input: st.Invite.Code, Name: "B", MicOn: true}, 900, 450, func(s *Session) {
				s.play = func(ctx context.Context, sp *speaker) {
					var dst [frameSize]float32
					for {
						if _, err := sp.Read(dst[:]); err != nil {
							return
						}
						if armed.Load() {
							select {
							case out <- event{sp.playedSeq, sp.lost != 0, time.Since(epoch)}:
							case <-ctx.Done():
								return
							}
						}
					}
				}
			})
			defer b.stop(t)
			a.waitAudio(t)
			a.Share(capture.Source{}, FullHD, false)
			pic := b.wait(t, func(s State) bool { return len(s.Others) == 1 && s.Others[0].Screen != nil }).Others[0].Screen
			due := time.Now().Add(9 * time.Second)
			for pic.nv12.Load() == nil && time.Now().Before(due) {
				time.Sleep(time.Millisecond)
			}
			if pic.nv12.Load() == nil {
				t.Fatal("no decoded video")
			}
			time.Sleep(400 * time.Millisecond)
			startTime := time.Now()
			armed.Store(true)
			last := pic.AcquireNV12()
			defer func() { last.Release() }()
			var video, voice []time.Duration
			var second [10]int
			for time.Since(startTime) < 10*time.Second {
				time.Sleep(time.Millisecond)
				f := pic.AcquireNV12()
				if f == nil || last == f {
					f.Release()
					continue
				}
				if f.Width != last.Width {
					t.Logf("decoded at %.2f width %d", time.Since(epoch).Seconds(), f.Width)
				}
				last.Release()
				last = f
				n := 0
				for i := range 10 {
					if f.Y[(f.Height*48/1080)*f.Width+(i*96+48)*f.Width/1920] > 128 {
						n |= 1 << i
					}
				}
				ts := stamps[n].Load()
				if ts != 0 {
					video = append(video, time.Since(epoch)-time.Duration(ts))
				}
				second[min(9, int(time.Since(startTime)/time.Second))]++
			}
			armed.Store(false)
			t.Logf("final width=%d failed=%t", last.Width, pic.Failed())
			lost, plc, prev := 0, 0, -1
			for len(out) > 0 {
				e := <-out
				if e.plc {
					plc++
					continue
				}
				ts := times[e.seq].Load()
				if ts == 0 {
					continue
				}
				if prev >= 0 {
					lost += int(uint16(e.seq - uint16(prev) - 1))
				}
				prev = int(e.seq)
				voice = append(voice, e.at-time.Duration(ts))
			}
			q := func(d []time.Duration, p int) time.Duration {
				if len(d) == 0 {
					return 0
				}
				slices.Sort(d)
				return d[(len(d)*p-1)/100].Round(time.Millisecond)
			}
			t.Logf("sent=%d injected=%d extraFEC=%d repairs=%d decoded=%d missing=%d PLC=%d voice p50=%v p95=%v video=%d fps=%v p50=%v p95=%v lastWidth=%d packets=%d datagrams=%d bytes=%d", sent.Load(), drops.Load(), deep.Load(), replies.Load(), len(voice), lost, plc, q(voice, 50), q(voice, 95), len(video), second, q(video, 50), q(video, 95), widths.Load(), records.Load(), grams.Load(), bytesOut.Load())
			if len(voice) < 400 || len(video) < 60 {
				t.Fatal("media stalled")
			}
		})
	}
}
