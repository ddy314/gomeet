package meeting

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ddy314/gomeet/internal/capture"
	"github.com/ddy314/gomeet/internal/relay"
	"github.com/ddy314/gomeet/internal/relaytest"
	"github.com/ddy314/gomeet/internal/vcodec"
)

func TestBurstRepair(t *testing.T) {
	for _, n := range []int{1, 2, 5, 12, 25} {
		var tx sentVoice
		var rx incomingVoice
		now := time.Now()
		var got []uint16
		deliver := func(p []byte) { got = append(got, sequence(p)) }
		for i := range 3 + n {
			data := tx.encode(sampleSpeech(i), 1, now, true)
			if i == 0 || i > n {
				rx.receive(data, now, deliver)
			}
			now = now.Add(frameTime)
		}
		req := rx.check(now, deliver)
		if n == 1 && req != nil {
			t.Fatal("isolated loss should need no feedback")
		}
		if n > 1 {
			if len(req) == 0 || int(req[voiceHeader+2]) != n-1 {
				t.Fatalf("wrong request for burst %d: %v", n, req)
			}
			// The fast request is lost. Both the second request and its
			// response must use the existing reliable route.
			now = now.Add(80 * time.Millisecond)
			req = rx.check(now, deliver)
			reply := tx.reply(req, 1, now)
			if len(req) < reliableMinimum || len(reply) < reliableMinimum || len(reply) > relay.MaxPacket {
				t.Fatalf("bad recovery size %d/%d", len(req), len(reply))
			}
			rx.receive(reply, now.Add(40*time.Millisecond), deliver)
			rx.receive(reply, now.Add(50*time.Millisecond), deliver)
		}
		if len(got) != 3+n {
			t.Fatalf("gap %d: got %v", n, got)
		}
		for i, seq := range got {
			if seq != uint16(65530+i) {
				t.Fatalf("duplicate or reorder %v", got)
			}
		}
	}
}

func TestAbandonHoleNotLaterSpeech(t *testing.T) {
	var tx sentVoice
	var rx incomingVoice
	now := time.Now()
	var got []uint16
	deliver := func(b []byte) { got = append(got, sequence(b)) }
	for i := range 60 {
		data := tx.encode(sampleSpeech(i), 1, now, true)
		if i < 2 || i >= 11 {
			rx.receive(data, now, deliver)
		}
		rx.check(now, deliver) // simulate loss of every request
		now = now.Add(frameTime)
	}
	if len(got) != 52 || got[2] != sequence(sampleSpeech(10)) || got[len(got)-1] != sequence(sampleSpeech(59)) {
		t.Fatalf("later speech stranded: %v", got)
	}
}

func TestRepairScope(t *testing.T) {
	var tx sentVoice
	now := time.Now()
	old := tx.encode(sampleSpeech(0), 1, now, true)
	req := voiceRecord(voiceRequest, 1, voiceHeader+3)
	req = binary.BigEndian.AppendUint16(req, sequence(sampleSpeech(0)))
	req = append(req, 1)
	if tx.reply(req, 2, now) != nil || tx.reply(req, 1, now.Add(time.Second)) != nil {
		t.Fatal("replied across mute or beyond history")
	}
	fresh := tx.encode(sampleSpeech(1), 3, now, true)
	if bytes.Contains(fresh, sampleSpeech(0)) || tx.reply(req, 3, now) != nil {
		t.Fatal("audio was preserved across devices")
	}
	var rx incomingVoice
	var seen int
	for _, b := range [][]byte{fresh, old, old[:voiceHeader+1], fresh} {
		rx.receive(b, now, func(p []byte) { seen++ })
	}
	if seen != 1 {
		t.Fatal("accepted stale or malformed audio")
	}
}

// Drop media after Pion/SRTP, before writing to the real transport.
// Verify the far end actually decodes each original sequence. PLC and
// repeated packets cannot make the assertion pass.
func testSpeechOutage(t *testing.T, endpoint relay.Endpoint, share bool) {
	t.Helper()
	if share && !vcodec.Available() {
		t.Skip("requires video components")
	}
	var armed atomic.Bool
	var packets, replies atomic.Int32
	const gap = 20
	a := start(t, Config{Create: true, Name: "Speech A", Server: endpoint, MicOn: true}, 450, 900, func(s *Session) {
		if share {
			s.capture = func(ctx context.Context, _ capture.Source, fps int, emit func(*image.RGBA)) error {
				paintFrames(ctx, fps, image.Pt(1920, 1080), false, emit)
				return ctx.Err()
			}
			s.encode = func(ctx context.Context, o vcodec.Options, frames <-chan *image.RGBA, emit func([]byte)) error {
				o.Encoder = softwareEncoder()
				return vcodec.Encode(ctx, o, frames, emit)
			}
		}
		s.writeMedia = func(conn *relay.Conn, m message) error {
			if armed.Load() && len(m.Packet) >= voiceHeader {
				switch string(m.Packet[:4]) {
				case voiceData:
					n := packets.Add(1)
					if n > 5 && n <= 5+gap {
						return nil
					}
				case voiceRetry:
					// Also drop early repairs to model a symmetric outage.
					if packets.Load() <= 5+gap {
						return nil
					}
					replies.Add(1)
				}
			}
			return conn.Send(m)
		}
	})
	defer a.stop(t)
	first := a.wait(t, func(s State) bool { return !s.Self.Muted })
	decoded := make(chan uint16, 512)
	b := start(t, Config{Name: "Speech B", Server: endpoint, Input: first.Invite.Code, MicOn: true}, 900, 450, func(s *Session) {
		s.play = func(ctx context.Context, sp *speaker) {
			var out [frameSize]float32
			for {
				_, err := sp.Read(out[:])
				if err != nil {
					return
				}
				if sp.lost == 0 && !quiet(out[:]) {
					select {
					case decoded <- sp.playedSeq:
					case <-ctx.Done():
						return
					}
				}
			}
		}
	})
	defer b.stop(t)
	a.waitAudio(t)
	var pic *Picture
	var frame *image.YCbCr
	if share {
		a.Share(capture.Source{}, FullHD, false)
		st := b.wait(t, func(s State) bool { return len(s.Others) == 1 && s.Others[0].Screen != nil })
		pic = st.Others[0].Screen
		waitFrame(t, pic, false)
		frame = pic.YUV()
	}
	for len(decoded) > 0 {
		<-decoded
	}
	deadline := time.After(7 * time.Second)
	next := func() uint16 {
		t.Helper()
		select {
		case seq := <-decoded:
			return seq
		case <-deadline:
			t.Fatal("audio never resumed")
			return 0
		}
	}
	firstSeq := next()
	armed.Store(true)
	seen := map[uint16]bool{firstSeq: true}
	for len(seen) < 80 {
		seq := next()
		seen[seq] = true
		if int16(seq-firstSeq) > 100 {
			break
		}
	}
	if replies.Load() == 0 || packets.Load() <= 5+gap {
		t.Fatalf("repair path not exercised: %d packets and %d replies", packets.Load(), replies.Load())
	}
	for i := range 80 {
		if !seen[firstSeq+uint16(i)] {
			t.Fatalf("missing decoded speech at offset %d after %d replies", i, replies.Load())
		}
	}
	a.waitAudio(t)
	if share && pic.YUV() == frame {
		t.Fatal("screen stalled during audio recovery")
	}
	t.Logf("sharing=%t: dropped 400ms, %d returned batches, 80 consecutive decoded voice frames, reverse speech active", share, replies.Load())
}

func TestSpeechOutage(t *testing.T)     { testSpeechOutage(t, relaytest.Start(t), false) }
func TestLiveSpeechOutage(t *testing.T) { testSpeechOutage(t, liveEndpoint(t), true) }

func TestVoiceReserve(t *testing.T) {
	l := newRoomLink(true, nil)
	defer l.Close()
	video := sampleSpeech(0)
	video[1] = videoPT
	for range 200 {
		l.writeIncoming(video)
	}
	before := l.incoming.Count()
	for i := range datagramFrames {
		l.writeIncoming(sampleSpeech(i))
	}
	if l.incoming.Count()-before != datagramFrames {
		t.Fatal("bulk video crowded out recovered voice")
	}
}

func TestMissingDatagramPath(t *testing.T) {
	var tx sentVoice
	var rx incomingVoice
	now := time.Now()
	var got []uint16
	deliver := func(b []byte) { got = append(got, sequence(b)) }
	for i := 0; i <= 100; i++ {
		data := tx.encode(sampleSpeech(i), 1, now, true)
		if i == 0 {
			rx.receive(data, now, deliver)
		} // all later live datagrams lost
		if req := rx.check(now, deliver); len(req) >= reliableMinimum {
			reply := tx.reply(req, 1, now)
			if len(reply) < reliableMinimum {
				t.Fatal("recovery also depends on the missing datagram path")
			}
			rx.receive(reply, now, deliver)
		}
		now = now.Add(frameTime)
	}
	if len(got) < 90 {
		t.Fatalf("only %d frames recovered over the ordered stream", len(got))
	}
	for i, seq := range got {
		if seq != sequence(sampleSpeech(i)) {
			t.Fatalf("out of order after frame %d", i)
		}
	}
	// Even if the whole connection was blocked beyond our repair window,
	// the next live packet must be delivered without waiting for old audio.
	data := tx.encode(sampleSpeech(220), 1, now.Add(2400*time.Millisecond), true)
	rx.receive(data, now.Add(2400*time.Millisecond), deliver)
	if got[len(got)-1] != sequence(sampleSpeech(220)) {
		t.Fatal("overdue gap blocked resumed speech")
	}
}
