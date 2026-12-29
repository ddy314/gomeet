package meeting

import (
	"bytes"
	"testing"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
)

// Bind real Pion tracks without starting ICE or opening devices.
type sequenceSink struct {
	webrtc.TrackLocalContext
	id      string
	ssrc    webrtc.SSRC
	headers []rtp.Header
}

func (s *sequenceSink) ID() string                              { return s.id }
func (s *sequenceSink) SSRC() webrtc.SSRC                       { return s.ssrc }
func (s *sequenceSink) SSRCRetransmission() webrtc.SSRC         { return 0 }
func (s *sequenceSink) SSRCForwardErrorCorrection() webrtc.SSRC { return 0 }
func (s *sequenceSink) WriteStream() webrtc.TrackLocalWriter    { return s }
func (s *sequenceSink) CodecParameters() []webrtc.RTPCodecParameters {
	return []webrtc.RTPCodecParameters{
		{RTPCodecCapability: voiceCodec, PayloadType: 111},
		{RTPCodecCapability: videoCodec, PayloadType: videoPT},
	}
}

func (s *sequenceSink) WriteRTP(h *rtp.Header, payload []byte) (int, error) {
	s.headers = append(s.headers, *h)
	return len(payload), nil
}

func (s *sequenceSink) Write(raw []byte) (int, error) {
	var p rtp.Packet
	if err := p.Unmarshal(raw); err != nil {
		return 0, err
	}
	return s.WriteRTP(&p.Header, p.Payload)
}

func TestPeerTrackVoiceStartsNearWrap(t *testing.T) {
	source, err := webrtc.NewTrackLocalStaticSample(voiceCodec, "voice", "gomeet", webrtc.WithRTPSequenceNumber(65530))
	if err != nil {
		t.Fatal(err)
	}
	sink := &sequenceSink{id: "late", ssrc: 42}
	if _, err := peerTrack(source).Bind(sink); err != nil {
		t.Fatal(err)
	}
	sample := media.Sample{Data: testFrame(t, .2), Duration: frameTime}
	for range 12 {
		if err := source.WriteSample(sample); err != nil {
			t.Fatal(err)
		}
	}
	// If the first 11 frames are lost, the first received packet must
	// still be in the same sequence cycle as the first transmitted one.
	first, received := sink.headers[0], sink.headers[11]
	if first.SequenceNumber >= 1<<15 || received.SequenceNumber != first.SequenceNumber+11 ||
		received.Timestamp-first.Timestamp != 11*frameSize {
		t.Fatalf("first=%+v received=%+v", first, received)
	}
}

func TestPeerTrackLateJoin(t *testing.T) {
	for _, codec := range []webrtc.RTPCodecCapability{voiceCodec, videoCodec} {
		t.Run(codec.MimeType, func(t *testing.T) {
			source, err := webrtc.NewTrackLocalStaticRTP(codec, "shared", "gomeet")
			if err != nil {
				t.Fatal(err)
			}
			first, second := peerTrack(source), peerTrack(source)
			a := &sequenceSink{id: "a", ssrc: 11}
			b := &sequenceSink{id: "b", ssrc: 22}
			if _, err := first.Bind(a); err != nil {
				t.Fatal(err)
			}
			send := func(seq uint16) {
				t.Helper()
				p := &rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: seq, Timestamp: uint32(seq) * 960}, Payload: []byte{1}}
				if err := source.WriteRTP(p); err != nil {
					t.Fatal(err)
				}
				if p.SequenceNumber != seq {
					t.Fatal("shared source sequence was modified")
				}
			}
			send(0)
			// Skip ahead to where the existing participant will receive 65530.
			// The new participant must still start in the lower half, even if
			// the first 11 packets never reach them.
			join := uint16(65530) - a.headers[0].SequenceNumber
			if _, err := second.Bind(b); err != nil {
				t.Fatal(err)
			}
			for i, delta := range []uint16{0, 1, 3, 2, 3, 5, 6, 11, 12} {
				send(join + delta)
				ah, bh := a.headers[i+1], b.headers[i]
				if b.headers[0].SequenceNumber >= 1<<15 || ah.SequenceNumber != 65530+delta ||
					bh.SequenceNumber != b.headers[0].SequenceNumber+delta {
					t.Fatalf("delta %d: first=%d second=%d", delta, ah.SequenceNumber, bh.SequenceNumber)
				}
				if ah.SSRC != 11 || bh.SSRC != 22 || ah.Timestamp != bh.Timestamp || ah.PayloadType != bh.PayloadType {
					t.Fatalf("binding metadata changed: %+v %+v", ah, bh)
				}
			}
			if err := second.Unbind(b); err != nil {
				t.Fatal(err)
			}
			n := len(b.headers)
			send(join + 13)
			if len(b.headers) != n || a.headers[len(a.headers)-1].SequenceNumber != 7 {
				t.Fatal("unbind disturbed a different participant")
			}
		})
	}
}

func TestPeerTrackRawWrite(t *testing.T) {
	sink := &sequenceSink{}
	w := &sequenceWriter{TrackLocalWriter: sink}
	packet := rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: 65535}, Payload: []byte{1, 2, 3}}
	raw, err := packet.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	original := bytes.Clone(raw)
	if _, err := w.Write(raw); err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteRTP(&packet.Header, packet.Payload); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, original) || packet.SequenceNumber != 65535 || sink.headers[0].SequenceNumber >= 1<<15 ||
		sink.headers[1].SequenceNumber != sink.headers[0].SequenceNumber {
		t.Fatal("retransmission or shared header changed")
	}
}
