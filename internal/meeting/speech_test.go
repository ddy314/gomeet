package meeting

import (
	"bytes"
	"context"
	"encoding/binary"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ddy314/gomeet/internal/relaytest"
	"github.com/egoist/mygo/plugins/audiocapture"
	"github.com/pion/rtp"
)

func sampleSpeech(i int) []byte {
	p := make([]byte, 146)
	p[0], p[1] = 0x80, 111
	binary.BigEndian.PutUint16(p[2:], uint16(65530+i))
	binary.BigEndian.PutUint32(p[8:], 123)
	p[12] = byte(i)
	return p
}

func TestSpeechRepair(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &room{media: make(chan queuedMedia, 1)}
		r.micEpoch.Store(1)
		write := r.packetWriter(t.Context(), "B", new(atomic.Uint32), true, nil)
		link := newRoomLink(true, nil)
		defer link.Close()
		s := newSpeaker(t.Context(), &meter{}, false)
		encoded := testFrame(t, .18)
		const count = 300
		go func() {
			for i := range count {
				packet := sampleSpeech(i)
				copy(packet[12:], encoded)
				write(packet)
				m := <-r.media
				if i%5 != 2 {
					link.deliver(m.Packet)
				}
				time.Sleep(frameTime)
			}
		}()
		go func() {
			var raw [1500]byte
			for {
				n, _, err := link.ReadFrom(raw[:])
				if err != nil {
					return
				}
				packet := new(rtp.Packet)
				if err := packet.Unmarshal(bytes.Clone(raw[:n])); err != nil {
					t.Error(err)
					return
				}
				packet.Payload = packet.Payload[:len(encoded)]
				s.pushPacket(packet)
			}
		}()
		var dst [frameSize]float32
		for i := range count {
			if _, err := s.Read(dst[:]); err != nil || s.lost != 0 || s.next != uint16(65531+i) {
				t.Fatalf("frame %d lost=%d err=%v", i, s.lost, err)
			}
		}
		t.Logf("%d frames played across sequence wrap, %d isolated datagrams removed", count, count/5)
	})
}

func TestSpeechBoundaries(t *testing.T) {
	r := &room{media: make(chan queuedMedia, 1)}
	r.micEpoch.Store(1)
	write := r.packetWriter(t.Context(), "B", new(atomic.Uint32), true, nil)
	write(sampleSpeech(0))
	old := <-r.media
	r.micEpoch.Add(1)
	write(sampleSpeech(1))
	if old.current(r) || !bytes.Equal((<-r.media).Packet, sampleSpeech(1)) {
		t.Fatal("voice retained across mute")
	}
	var repair speechRepair
	now := time.Now()
	repair.wrap(sampleSpeech(0), 1, now)
	if !bytes.Equal(repair.wrap(sampleSpeech(1), 1, now.Add(time.Second)), sampleSpeech(1)) {
		t.Fatal("replayed stale speech")
	}
}

func TestVideoBackpressure(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	blocked := make(chan struct{})
	r := &room{media: make(chan queuedMedia, 1)}
	r.vq.start(ctx, func(message) error { close(blocked); <-ctx.Done(); return nil }, func() { t.Error("closed") })
	write := r.packetWriter(ctx, "B", new(atomic.Uint32), true, nil)
	frame := sampleSpeech(0)
	frame[1] = 128 | videoPT
	write(frame)
	<-blocked
	for range cap(r.vq.pending) {
		write(frame)
	}
	done := make(chan struct{})
	go func() { write(frame); write(sampleSpeech(2)); close(done) }()
	select {
	case <-done:
		if !bytes.Equal((<-r.media).Packet, sampleSpeech(2)) {
			t.Fatal("voice delayed behind video")
		}
	case <-time.After(60 * time.Millisecond):
		t.Fatal("stalled video blocked Pion")
	}
}

func TestVoiceClock(t *testing.T) {
	var p peer
	now := time.Now()
	if p.audioStalled(now, true) || !p.audioStalled(now.Add(5*time.Second), true) {
		t.Fatal("missed a stalled clock")
	}
	p.lastDecoded.Store(now.Add(5 * time.Second).UnixMilli())
	if p.audioStalled(now.Add(6*time.Second), true) {
		t.Fatal("mistook quiet speech for stalled track")
	}
	p.Muted = true
	if p.audioStalled(now.Add(time.Minute), true) {
		t.Fatal("false alert during mute")
	}
}

func TestReopenMicrophone(t *testing.T) {
	endpoint := relaytest.Start(t)
	var opens atomic.Int32
	a := start(t, Config{Create: true, Name: "A", Server: endpoint, MicOn: true}, 450, 900, func(s *Session) {
		normal := s.backend
		s.backend = audiocapture.NewFakeBackend(nil, func(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
			if opens.Add(1) == 1 {
				return stalledMic{&captureStream{pcm: audiocapture.NewRingBuffer(frameSize), ready: make(chan struct{}, 1), closed: make(chan struct{}), stop: func() {}}}, nil
			}
			return normal.Open(req)
		})
	})
	defer a.stop(t)
	first := a.wait(t, func(s State) bool { return !s.Self.Muted })
	b := start(t, Config{Name: "B", Server: endpoint, Input: first.Invite.Code}, 900, 450)
	defer b.stop(t)
	b.waitAudio(t)
	if opens.Load() != 2 {
		t.Fatal("unexpected number of microphone opens", opens.Load())
	}
	a.ToggleMic()
	a.wait(t, func(s State) bool { return s.Self.Muted })
}
