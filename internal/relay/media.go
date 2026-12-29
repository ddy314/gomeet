package relay

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"sync"
)

// OrderedMinimum is also used for padding by older clients. In particular
// a short video tail must never overtake its earlier slices after removal
// of the base64 overhead. The same applies to reliable speech retries.
const (
	OrderedMinimum = 810
	maxDatagram    = 1100
	maxPeerID      = 64
	toPeer         = 1
	fromPeer       = 2
	legacyTo       = `{"type":"media","to":"`
	legacyFrom     = `{"type":"media","from":"`
	legacyPacket   = `","packet":"`
)

// Only used until Write or SendDatagram returns. Received packets, which
// can outlive their Message in a speech repair queue, are never recycled.
type mediaFrame [2 + 128 + (MaxPacket+2)/3*4]byte

var mediaFrames = sync.Pool{New: func() any { return new(mediaFrame) }}

func safeID(id string) bool {
	if len(id) == 0 || len(id) > maxPeerID {
		return false
	}
	for i := 0; i < len(id); i++ {
		b := id[i]
		if !(b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z' || b >= '0' && b <= '9') {
			return false
		}
	}
	return true
}

// gomeet/2 media body: direction, one-byte ID length, ASCII ID, ciphertext.
// The outer stream length or QUIC datagram boundary delimits the packet.
// gomeet/1 uses the exact encoding/json spelling for these same fields.
func appendMedia(buf []byte, m Message, v2 bool) ([]byte, error) {
	id, tag, prefix := m.To, byte(toPeer), legacyTo
	if id == "" {
		id, tag, prefix = m.From, fromPeer, legacyFrom
	} else if m.From != "" {
		return nil, errors.New("ambiguous media address")
	}
	if !safeID(id) || len(m.Packet) == 0 || len(m.Packet) > MaxPacket {
		return nil, errors.New("invalid media")
	}
	if v2 {
		buf = append(buf, tag, byte(len(id)))
		buf = append(buf, id...)
		return append(buf, m.Packet...), nil
	}
	buf = append(buf, prefix...)
	buf = append(buf, id...)
	buf = append(buf, legacyPacket...)
	buf = base64.StdEncoding.AppendEncode(buf, m.Packet)
	return append(buf, '"', '}'), nil
}

func addressed(tag byte, id string, packet []byte) Message {
	m := Message{Type: "media", Packet: packet}
	if tag == toPeer {
		m.To = id
	} else {
		m.From = id
	}
	return m
}

func decodeMessage(b []byte, v2 bool) (Message, error) {
	if v2 && len(b) >= 2 && (b[0] == toPeer || b[0] == fromPeer) {
		end := 2 + int(b[1])
		if len(b) <= end || len(b)-end > MaxPacket || !safeID(string(b[2:end])) {
			return Message{}, errors.New("invalid binary media")
		}
		return addressed(b[0], string(b[2:end]), b[end:]), nil
	}
	if !v2 {
		if m, ok := legacyMedia(b); ok {
			return m, nil
		}
	}
	var m Message
	err := json.Unmarshal(b, &m)
	return m, err
}

// Fast path for canonical old relay output. Other JSON, including field
// reordering and escaped strings, still uses the original decoder.
func legacyMedia(b []byte) (Message, bool) {
	tag := byte(fromPeer)
	if bytes.HasPrefix(b, []byte(legacyFrom)) {
		b = b[len(legacyFrom):]
	} else if bytes.HasPrefix(b, []byte(legacyTo)) {
		tag = toPeer
		b = b[len(legacyTo):]
	} else {
		return Message{}, false
	}
	i := bytes.IndexByte(b, '"')
	if i < 0 || !safeID(string(b[:i])) || !bytes.HasPrefix(b[i:], []byte(legacyPacket)) || !bytes.HasSuffix(b, []byte(`"}`)) || len(b) < i+len(legacyPacket)+2 {
		return Message{}, false
	}
	data := b[i+len(legacyPacket) : len(b)-2]
	if len(data) > base64.StdEncoding.EncodedLen(MaxPacket) || bytes.IndexByte(data, '\r') >= 0 || bytes.IndexByte(data, '\n') >= 0 {
		return Message{}, false
	}
	packet, err := base64.StdEncoding.AppendDecode(nil, data)
	if err != nil || len(packet) == 0 || len(packet) > MaxPacket {
		return Message{}, false
	}
	return addressed(tag, string(b[:i]), packet), true
}
