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
