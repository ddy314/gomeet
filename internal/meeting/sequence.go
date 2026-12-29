package meeting

import (
	"sync"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

// The shared packetizer can be near 65535 when someone joins. If their first
// packets are lost across that wrap, their receiver misses the initial SRTP
// rollover. Give each binding Pion's normal low starting sequence instead.
func peerTrack(track webrtc.TrackLocal) webrtc.TrackLocal {
	return &sequenceTrack{TrackLocal: track}
}

type sequenceTrack struct{ webrtc.TrackLocal }

func (t *sequenceTrack) Bind(ctx webrtc.TrackLocalContext) (webrtc.RTPCodecParameters, error) {
	return t.TrackLocal.Bind(sequenceContext{
		TrackLocalContext: ctx,
		writer:            &sequenceWriter{TrackLocalWriter: ctx.WriteStream()},
	})
}

type sequenceContext struct {
	webrtc.TrackLocalContext
	writer *sequenceWriter
}

func (c sequenceContext) WriteStream() webrtc.TrackLocalWriter { return c.writer }

type sequenceWriter struct {
	webrtc.TrackLocalWriter
	first  sync.Once
	offset uint16
}

// Apply a constant offset before interceptors and SRTP. Preserve gaps,
// reordering and retransmissions without modifying the shared RTP header.
func (w *sequenceWriter) WriteRTP(h *rtp.Header, payload []byte) (int, error) {
	w.first.Do(func() {
		w.offset = rtp.NewRandomSequencer().NextSequenceNumber() - h.SequenceNumber
	})
	header := *h
	header.SequenceNumber += w.offset
	return w.TrackLocalWriter.WriteRTP(&header, payload)
}

func (w *sequenceWriter) Write(raw []byte) (int, error) {
	var packet rtp.Packet
	if err := packet.Unmarshal(raw); err != nil {
		return 0, err
	}
	return w.WriteRTP(&packet.Header, packet.Payload)
}
