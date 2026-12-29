package meeting

import (
	"context"
	"io"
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

// A blackout is followed by a short burst of repairs. The first live
// packet may win the race against the older packets in that burst.
func TestDatagramRepairBurst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
		defer cancel()
		s := newSpeaker(ctx, &meter{}, false)
		voice, silence := testFrame(t, .2), testFrame(t, 0)
		const base, speaking, count = 65530, 350, 450
		send := func(i int) {
			payload := voice
			if i >= speaking {
				payload = silence
			}
			s.pushPacket(&rtp.Packet{Header: rtp.Header{SequenceNumber: uint16(base + i), Timestamp: uint32(i * frameSize)}, Payload: payload})
		}
		var pcm [frameSize]float32
		read := func(i int) {
			t.Helper()
			if n, err := s.Read(pcm[:]); err != nil || n != frameSize || s.lost != 0 || s.next != uint16(base+i+1) || quiet(pcm[:]) {
				t.Fatalf("expected audible frame %d, next %d lost %d err %v", i, s.next, s.lost, err)
			}
		}
		start := time.Now()
		send(0)
		read(0)
		resume := start.Add(500 * time.Millisecond)
		go func() {
			time.Sleep(time.Until(resume))
			send(25)
			for i := 0; i < 25; i++ {
				send(i) // Includes one already played packet.
			}
			for i := 26; i < count; i++ {
				select {
				case <-ctx.Done():
					return
				case <-time.After(frameTime):
					send(i)
				}
			}
		}()
		for !s.deadline.IsZero() {
			if _, err := s.Read(pcm[:]); err != nil || s.lost == 0 {
				t.Fatalf("did not pause, %v", err)
			}
		}
		var peak int
		for i := 1; i < speaking; i++ {
			read(i)
			peak = max(peak, len(s.buffer))
			if i == 1 && time.Since(resume) != minPlayoutDelay {
				t.Fatalf("startup after burst %v", time.Since(resume))
			}
		}
		// Keep all real speech even beyond the five-second settling time.
		lag := time.Since(start) - (speaking-1)*frameTime
		if lag != resume.Sub(start)-frameTime+minPlayoutDelay || peak > datagramFrames {
			t.Fatalf("unexpected speech lag %v, peak %d frames", lag, peak)
		}
		trimmed := 0
		for i := speaking; i < count; i++ {
			n, err := s.Read(pcm[:])
			if err != nil || s.lost != 0 || s.next != uint16(base+i+1) {
				t.Fatalf("sequence %d next=%d lost=%d err=%v", i, s.next, s.lost, err)
			}
			if n == frameSize/2 {
				trimmed++
			}
		}
		endLag := time.Since(start) - (count-1)*frameTime
		if endLag < minPlayoutDelay || endLag > 2*frameTime || trimmed > 48 {
			t.Fatalf("unexpected lag %v after %d quiet trims", endLag, trimmed)
		}
		t.Logf("500ms blackout: peak queued=%d frames, speech lag=%v, lag after 2s silence=%v (%d half-frame trims)", peak, lag, endLag, trimmed)
	})
}

func TestBoundedMissingRun(t *testing.T) {
	for _, ordered := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			s := newSpeaker(ctx, &meter{}, ordered)
			voice := testFrame(t, .2)
			var pcm [frameSize]float32
			for _, seq := range []uint16{10, 17, 18, 19, 20} {
				s.pushPacket(&rtp.Packet{Header: rtp.Header{SequenceNumber: seq}, Payload: voice})
			}
			for i := 0; i < 7; i++ {
				if _, err := s.Read(pcm[:]); err != nil {
					t.Fatal(err)
				}
				if i >= 3 && (s.next != uint16(i+15) || s.lost != 0 || quiet(pcm[:])) {
					t.Fatalf("ordered=%v still playing an empty gap at step %d, next %d", ordered, i, s.next)
				}
			}
		})
	}
}

func TestAudioReaderRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		calls := 0
		valid := new(rtp.Packet)
		read := func() (*rtp.Packet, error) {
			calls++
			if calls <= 4 {
				return nil, io.ErrUnexpectedEOF
			}
			return valid, nil
		}
		if p, err := retryAudioRead(t.Context(), read); err != nil || p != valid || time.Since(start) != 75*time.Millisecond {
			t.Fatalf("failed to resume: packet %p, err %v, elapsed %v", p, err, time.Since(start))
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		calls = 0
		_, err := retryAudioRead(ctx, func() (*rtp.Packet, error) { calls++; return nil, io.ErrUnexpectedEOF })
		if err != context.DeadlineExceeded || calls > 15 {
			t.Fatalf("did not back off and cancel: %d calls, %v", calls, err)
		}
		_, err = retryAudioRead(t.Context(), func() (*rtp.Packet, error) { return nil, io.EOF })
		if err != io.EOF {
			t.Fatalf("did not stop at EOF: %v", err)
		}
	})
}

func TestDatagramClockRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		defer cancel()
		s := newSpeaker(ctx, &meter{}, false)
		voice := testFrame(t, .2)
		var dst [frameSize]float32
		for _, seq := range []uint16{18000, 50, 65530, 10} {
			s.pushPacket(&rtp.Packet{Header: rtp.Header{SequenceNumber: seq, Timestamp: 9000}, Payload: voice})
			if n, err := s.Read(dst[:]); err != nil || n != frameSize || s.next != seq+1 || s.lost != 0 || quiet(dst[:]) {
				t.Fatalf("new clock %d not audible, next=%d lost=%d err=%v", seq, s.next, s.lost, err)
			}
			for i := 0; !s.deadline.IsZero(); i++ {
				if _, err := s.Read(dst[:]); err != nil || i > 2 {
					t.Fatalf("did not pause after missing packets: %v", err)
				}
			}
			time.Sleep(200 * time.Millisecond)
			// Neither a played packet nor a much older duplicate should
			// start playback during a pause.
			s.queue(&rtp.Packet{Header: rtp.Header{SequenceNumber: seq, Timestamp: 9000}, Payload: voice})
			stamp := uint32(9000)
			s.queue(&rtp.Packet{Header: rtp.Header{SequenceNumber: seq - 55, Timestamp: stamp - 55*frameSize}, Payload: voice})
			if !s.deadline.IsZero() {
				t.Fatal("replayed old audio during a pause")
			}
		}
	})
}
