package meeting

import (
	"context"
	"math"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pion/opus"
	"github.com/pion/rtp"
)

func testFrame(t *testing.T, gain float32) []byte {
	t.Helper()
	enc, err := opus.NewEncoder(opus.WithApplication(opus.ApplicationVoIP), opus.WithBitrate(48000))
	if err != nil {
		t.Fatal(err)
	}
	var pcm [frameSize]float32
	for i := range pcm {
		pcm[i] = gain * float32(math.Sin(2*math.Pi*450*float64(i)/sampleRate))
	}
	var data [1276]byte
	n, err := enc.EncodeFloat32(pcm[:], data[:])
	if err != nil {
		t.Fatal(err)
	}
	return data[:n]
}

func TestStreamPlayout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		s := newSpeaker(ctx, &meter{}, true)
		voice := testFrame(t, .25)
		const count = 200
		start := time.Now()
		go func() {
			for i := range count {
				// Hold 400 ms of traffic each second, then release it all
				// together. Cross the RTP wrap inside the first burst.
				at := i
				if i%50 >= 20 && i%50 < 40 {
					at += 40 - i%50
				}
				time.Sleep(time.Until(start.Add(time.Duration(at) * frameTime)))
				s.packets <- &rtp.Packet{Header: rtp.Header{SequenceNumber: uint16(65505 + i)}, Payload: voice}
			}
		}()
		var dst [frameSize]float32
		var last time.Time
		for i := range count {
			n, err := s.Read(dst[:])
			if err != nil || n != frameSize || s.lost != 0 || s.next != uint16(65506+i) {
				t.Fatalf("frame %d: next=%d lost=%d n=%d err=%v", i, s.next, s.lost, n, err)
			}
			if i == 0 && time.Since(start) != 2*frameTime {
				t.Fatal("unexpected startup delay", time.Since(start))
			}
			if i > 0 && i != 20 && time.Since(last) != frameTime {
				t.Fatalf("interruption at frame %d after %v", i, time.Since(last))
			}
			last = time.Now()
		}
	})
}

func TestStreamWindow(t *testing.T) {
	s := newSpeaker(t.Context(), &meter{}, true)
	for i := -10; i < streamFrames; i++ {
		s.queue(&rtp.Packet{Header: rtp.Header{SequenceNumber: uint16(i)}})
	}
	if len(s.buffer) != streamFrames || s.next != 0 {
		t.Fatalf("wanted newest window across wrap, got %d frames from %d", len(s.buffer), s.next)
	}
	s.queue(&rtp.Packet{Header: rtp.Header{SequenceNumber: 600}})
	if len(s.buffer) != 1 || s.next != 600 {
		t.Fatal("played stale audio across discontinuity")
	}
}

func TestStreamDelayRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSpeaker(t.Context(), &meter{}, true)
		silence, voice := testFrame(t, 0), testFrame(t, .25)
		for i := range 12 {
			s.queue(&rtp.Packet{Header: rtp.Header{SequenceNumber: uint16(i)}, Payload: silence})
		}
		var dst [frameSize]float32
		read := func(want int) {
			t.Helper()
			due := s.deadline
			n, err := s.Read(dst[:])
			if err != nil || n != want || s.deadline.Sub(due) != time.Duration(want)*frameTime/frameSize {
				t.Fatalf("got %d samples in %v, want %d samples, err=%v", n, s.deadline.Sub(due), want, err)
			}
		}
		read(frameSize) // Keep the cushion while the connection is unstable.
		time.Sleep(time.Until(s.trimAfter))
		s.deadline = time.Now().Add(frameTime)
		read(frameSize / 2)
		read(frameSize) // Limit how frequently silence can be shortened.
		s.trimAfter = time.Now()
		s.buffer[s.next].Payload = voice
		read(frameSize) // Never trim speech, even with a backlog.
	})
}

func TestQuietBitrate(t *testing.T) {
	enc, err := opus.NewEncoder(opus.WithApplication(opus.ApplicationVoIP), opus.WithBitrate(voiceBitrate))
	if err != nil {
		t.Fatal(err)
	}
	dec, err := opus.NewDecoderWithOutput(sampleRate, 1)
	if err != nil {
		t.Fatal(err)
	}
	var rate voiceRate
	var pcm, decoded [frameSize]float32
	var packet [1276]byte
	for i := range 40 {
		clear(pcm[:])
		if i < 5 || i >= 30 {
			for j := range pcm {
				pcm[j] = .15 * float32(math.Sin(2*math.Pi*450*float64(j)/sampleRate))
			}
		}
		if err := rate.update(enc, pcm[:]); err != nil {
			t.Fatal(err)
		}
		n, err := enc.EncodeFloat32(pcm[:], packet[:])
		if err != nil {
			t.Fatal(err)
		}
		want := voiceBitrate
		if i >= 14 && i < 30 {
			want = quietBitrate
		}
		if n != want/8/50 {
			t.Fatalf("frame %d used %d bytes", i, n)
		}
		if got, err := dec.DecodeToFloat32(packet[:n], decoded[:]); err != nil || got != frameSize {
			t.Fatalf("frame %d decoded %d samples: %v", i, got, err)
		}
	}
}

// Send 300 frames across an RTP sequence wrap. One trace is stable, the
// other delays one packet per 25 frames past two subsequent packets.
func TestPlayoutTrace(t *testing.T) {
	for _, d := range []time.Duration{0, 55 * time.Millisecond} {
		t.Run(d.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const count = 300
				s := newSpeaker(t.Context(), &meter{}, false)
				voice := testFrame(t, .2)
				start := time.Now()
				for i := range count {
					delay := time.Duration(i) * frameTime
					if i%25 == 12 {
						delay += d
					}
					go func() {
						time.Sleep(delay)
						s.packets <- &rtp.Packet{Header: rtp.Header{SequenceNumber: uint16(65505 + i)}, Payload: voice}
					}()
				}
				var pcm [frameSize]float32
				var first, peak time.Duration
				concealed := 0
				holds := 0
				for i := 0; i < count; {
					n, err := s.Read(pcm[:])
					if n == frameSize && err == nil && s.next == uint16(65505+i) {
						holds++
						if holds > 4 {
							t.Fatal("excessive holding")
						}
						continue
					}
					if err != nil || n != frameSize || s.next != uint16(65506+i) {
						t.Fatalf("frame %d seq %d samples %d %v", i, s.next, n, err)
					}
					delay := time.Since(start) - time.Duration(i)*frameTime
					if i == 0 {
						first = delay
					}
					peak = max(delay, peak)
					if s.lost > 0 {
						concealed++
					}
					i++
				}
				if first != minPlayoutDelay || peak > maxPlayoutDelay || concealed+holds > 3 {
					t.Fatalf("startup=%v peak=%v skipped=%d holds=%d", first, peak, concealed, holds)
				}
				if d == 0 && (concealed+holds != 0 || peak != first) {
					t.Fatal("stable transport should not need concealment")
				}
				t.Logf("startup=%v peak=%v skipped=%d/%d hold=%d", first, peak, concealed, count, holds)
			})
		})
	}
}

func TestDatagramLossAndRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSpeaker(t.Context(), &meter{}, false)
		silence := testFrame(t, 0)
		add := func(seq uint16) { s.queue(&rtp.Packet{Header: rtp.Header{SequenceNumber: seq}, Payload: silence}) }
		var pcm [frameSize]float32
		add(1)
		add(3) // Packet 2 never arrives.
		for range 3 {
			if _, err := s.Read(pcm[:]); err != nil {
				t.Fatal(err)
			}
		}
		add(3) // Duplicate of an already played frame.
		if s.next != 4 || s.target != minPlayoutDelay || s.delay != minPlayoutDelay {
			t.Fatal("loss or duplicate inflated delay")
		}
		// Simulate a settled network after a period of late datagrams.
		s.delay, s.target = 3*frameTime, 3*frameTime
		s.trimAfter = time.Now()
		for seq := uint16(4); seq < 55; seq++ {
			add(seq)
			add(seq + 1)
			if _, err := s.Read(pcm[:]); err != nil {
				t.Fatal(err)
			}
		}
		if s.delay != minPlayoutDelay || s.target != minPlayoutDelay {
			t.Fatal("did not release extra delay during quiet", s.delay)
		}
	})
}

func TestDatagramWindow(t *testing.T) {
	s := newSpeaker(t.Context(), &meter{}, false)
	for i := -6; i < datagramFrames; i++ {
		s.queue(&rtp.Packet{Header: rtp.Header{SequenceNumber: uint16(i)}})
	}
	if len(s.buffer) != datagramFrames || s.next != 0 {
		t.Fatal("burst should keep newest frames across sequence wrap")
	}
	s.queue(&rtp.Packet{Header: rtp.Header{SequenceNumber: 300}})
	if len(s.buffer) != 1 || s.next != 300 {
		t.Fatal("kept stale packets after a discontinuity")
	}
}
