package meeting

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/egoist/mygo/plugins/audiocapture"
	"github.com/pion/rtp"
)

// One clock drives both the redundant voice path and actual Opus playout.
// Measure delay from nominal send time, excluding devices and network RTT.
func TestVoicePlayoutLatency(t *testing.T) {
	for _, tc := range []struct {
		name      string
		dropEvery int
		jitter    []int
		wantPLC   int
	}{
		{"steady", 0, []int{0}, 0},
		{"isolated", 5, []int{0, 5, 1, 8, 2, 3, 7}, 0},
		{"late_copy", 5, []int{0, 5, 1, 16, 2}, 1},
		{"late_primary", 0, []int{0, 0, 0, 0, 0, 46, 39, 21, 6}, 1},
		{"two_concealed", 0, []int{0, 0, 0, 0, 0, 65, 46, 27, 8}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const count = 300
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				s := newSpeaker(ctx, &meter{}, false)
				payload := testFrame(t, .2)
				start := time.Now()
				go func() {
					var tx sentVoice
					var rx incomingVoice
					for i := range count {
						sent := start.Add(time.Duration(i) * frameTime)
						packet := sampleSpeech(i)
						copy(packet[12:], payload)
						record := tx.encode(packet, 1, sent, true)
						if tc.dropEvery > 0 && i%tc.dropEvery == 2 {
							continue
						}
						time.Sleep(time.Until(sent.Add(time.Duration(tc.jitter[i%len(tc.jitter)]) * time.Millisecond)))
						rx.receive(record, time.Now(), func(p []byte) {
							s.pushPacket(&rtp.Packet{Header: rtp.Header{SequenceNumber: sequence(p)}, Payload: p[12 : 12+len(payload)]})
						})
					}
				}()
				var dst [frameSize]float32
				// Model the first device callback immediately after the
				// first write, both single and paired 10 ms periods.
				regular := audiocapture.NewRingBuffer(4 * frameSize)
				burst := audiocapture.NewRingBuffer(4 * frameSize)
				var first, peak, lag time.Duration
				var previous time.Time
				last, missing, plc := -1, 0, 0
				for last < count-1 {
					n, err := s.Read(dst[:])
					if err != nil || n != frameSize {
						t.Fatalf("samples=%d err=%v", n, err)
					}
					if !previous.IsZero() && time.Since(previous) != frameTime {
						t.Fatalf("decoder cadence %v after frame %d", time.Since(previous), last)
					}
					var period [frameSize / 2]float32
					if !previous.IsZero() && regular.Read(period[:]) != len(period) {
						t.Fatal("underrun on second device callback")
					}
					for _, feed := range []*audiocapture.RingBuffer{regular, burst} {
						queuePlayback(feed, dst[:n], previous.IsZero())
						if feed.Read(period[:]) != len(period) || feed.Dropped() != 0 {
							t.Fatal("playback queue overrun or underrun")
						}
					}
					if burst.Read(period[:]) != len(period) {
						t.Fatal("underrun on paired callbacks")
					}
					previous = time.Now()
					if s.lost > 0 || last >= 0 && s.playedSeq == uint16(65530+last) {
						plc++
						continue
					}
					i := int(s.playedSeq - uint16(65530))
					if i <= last || i >= count || quiet(dst[:]) {
						t.Fatalf("unexpected frame %d after %d", i, last)
					}
					missing += i - last - 1
					lag = time.Since(start) - time.Duration(i)*frameTime
					if i == 0 {
						first = lag
					}
					peak = max(peak, lag)
					last = i
				}
				t.Logf("startup=%s peak=%s final=%s missed=%d/%d concealment=%d", first, peak, lag, missing, count, plc)
				if first != 30*time.Millisecond || missing != 0 || plc != tc.wantPLC || peak != first+time.Duration(plc)*frameTime {
					t.Fatal("unexpected playout latency or missing speech")
				}
			})
		})
	}
}

func TestComputerPlayoutCushion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSpeaker(t.Context(), &meter{}, false)
		s.computerSound = true
		silence := testFrame(t, 0)
		start := time.Now()
		go func() {
			for i := range 100 {
				if i%5 == 0 {
					at := time.Duration(i) * frameTime
					if i%10 == 5 {
						at += 18 * time.Millisecond
					}
					time.Sleep(time.Until(start.Add(at)))
				}
				s.pushPacket(&rtp.Packet{Header: rtp.Header{SequenceNumber: uint16(i)}, Payload: silence})
			}
		}()
		var pcm [frameSize]float32
		for i := range 100 {
			n, err := s.Read(pcm[:])
			if err != nil || n != frameSize || s.lost != 0 || s.playedSeq != uint16(i) || time.Since(start) != time.Duration(i+2)*frameTime {
				t.Fatalf("unexpected bundled computer audio at %d: n=%d lost=%d error=%v elapsed=%v", i, n, s.lost, err, time.Since(start))
			}
		}
	})
}

func TestAdaptiveConcealmentBound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSpeaker(t.Context(), &meter{}, false)
		payload := testFrame(t, .2)
		for _, seq := range []uint16{65535, 6, 7} {
			s.queue(&rtp.Packet{Header: rtp.Header{SequenceNumber: seq}, Payload: payload})
		}
		// A recent late packet requested a larger target. Even if the
		// next several packets never arrive, allow just two PLC frames.
		s.target = maxPlayoutDelay
		s.trimAfter = time.Now().Add(time.Second)
		var pcm [frameSize]float32
		for i := range 4 {
			if _, err := s.Read(pcm[:]); err != nil {
				t.Fatal(err)
			}
			if i == 3 && (s.lost != 0 || s.playedSeq != 6 || quiet(pcm[:])) {
				t.Fatalf("concealment delayed available audio: lost=%d sequence=%d", s.lost, s.playedSeq)
			}
		}
	})
}
