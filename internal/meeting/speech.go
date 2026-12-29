package meeting

import (
	"bytes"
	"encoding/binary"
	"time"
)

func audioRTP(p []byte) bool {
	return len(p) >= 12 && p[0]>>6 == 2 && p[1]&127 == 111
}

// Send one previous encrypted voice frame alongside the current one. A
// single missing datagram can then be recovered before its playout time.
// Use the same envelope understood by older clients and the same packet
// rate. Never include a frame from before a mute or a device change.
type speechRepair struct {
	prev  []byte
	epoch uint64
	last  time.Time
}

func (s *speechRepair) wrap(packet []byte, epoch uint64, now time.Time) []byte {
	out := packet
	if s.epoch == epoch && len(s.prev) >= 12 && now.Sub(s.last) < 4*frameTime &&
		len(s.prev)+len(packet)+8 <= 740 &&
		binary.BigEndian.Uint16(s.prev[2:])+1 == binary.BigEndian.Uint16(packet[2:]) &&
		bytes.Equal(s.prev[8:12], packet[8:12]) {
		out = make([]byte, 0, len(s.prev)+len(packet)+8)
		out = append(out, bundleHeader...)
		out = binary.BigEndian.AppendUint16(out, uint16(len(s.prev)))
		out = append(out, s.prev...)
		out = binary.BigEndian.AppendUint16(out, uint16(len(packet)))
		out = append(out, packet...)
	}
	s.prev = append(s.prev[:0], packet...)
	s.epoch, s.last = epoch, now
	return out
}
