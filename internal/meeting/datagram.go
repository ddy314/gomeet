package meeting

import (
	"encoding/binary"
	"sync/atomic"
	"time"

	"github.com/ddy314/gomeet/internal/relay"
)

// The existing relay routes <=740 bytes on its low-delay QUIC path and
// >=810 on the reliable stream. Every GD3 record carries a per-track
// serial so a small delta cannot overtake its reference on the other path.
// Fields: tag, serial, capture-side monotonic ms, bundle size, track, shard.
// 255 identifies an ordered bundle. All payloads are still SRTP ciphertext.
const (
	videoData    = "\xf9GD3"
	videoHeader  = 16
	shardBytes   = 720
	streamShard  = 255
	windowSize   = 32
	reorderLimit = 28 * time.Millisecond
)

var videoEpoch = time.Now()

// Fragment only small delta pictures. Include one XOR shard for multi-part
// pictures. If the packet budget is tight, use one stream record instead.
func (q *videoQueue) transmit(m videoMessage, send func(message) error) error {
	if m.path == nil {
		return send(m.message)
	}
	now := time.Now()
	l := m.path
	id := l.tx[m.kind]
	l.tx[m.kind]++
	body := m.Packet[videoHeader:]
	size := len(body)
	count := (size + shardBytes - 1) / shardBytes
	h := m.Packet[:videoHeader:videoHeader]
	copy(h[:], videoData)
	binary.BigEndian.PutUint32(h[4:], id)
	binary.BigEndian.PutUint32(h[8:], uint32(m.created.Sub(videoEpoch).Milliseconds()))
	binary.BigEndian.PutUint16(h[12:], uint16(size))
	h[14] = byte(m.kind)
	repair := l.repair.Load()
	wire := m.message
	if !m.fast || count > 3 || now.UnixMilli() < q.protectedUntil.Load() || len(q.pending) > 2 || count > 1 && (q.pace.Tokens() < float64(count+3) || !q.pace.AllowN(now, count)) {
		h[15] = streamShard
		if repair {
			l.cache[m.kind].save(id, m, now)
		}
		if len(wire.Packet) < reliableMinimum {
			wire.Packet = m.Packet[:reliableMinimum]
			clear(wire.Packet[len(m.Packet):])
		}
		err := send(wire)
		if repair && err == nil {
			l.cache[m.kind].written(id)
		}
		return err
	}
	h[15] = 0
	if repair {
		l.cache[m.kind].save(id, m, now)
	}
	if count == 1 {
		return send(wire)
	}
	var parity [shardBytes]byte
	for i := 0; i < count; i++ {
		part := body[i*shardBytes : min(size, (i+1)*shardBytes)]
		for j, b := range part {
			parity[j] ^= b
		}
		h[15] = byte(i)
		// Reuse the preceding, already sent part for header space.
		start := i * shardBytes
		wire.Packet = m.Packet[start : start+videoHeader+len(part)]
		copy(wire.Packet, h)
		if !m.current() {
			return nil
		}
		if err := send(wire); err != nil {
			return err
		}
	}
	if m.current() {
		h[15] = byte(count)
		wire.Packet = append(m.Packet[:videoHeader], parity[:]...)
		return send(wire)
	}
	return nil
}

type videoSlot struct {
	arrived  time.Time
	data     []byte
	mask     byte
	parity   []byte
	complete bool
}
type videoWindow struct {
	needIDR     atomic.Bool // also written by the RTP reader
	nextRequest time.Time
	requested   bool
	next        uint32
	gap         time.Time
	slots       [windowSize]videoSlot
}

func (l *mediaPath) receiveVideo(b []byte, now time.Time, deliver func([]byte)) {
	if len(b) < videoHeader {
		return
	}
	serial := binary.BigEndian.Uint32(b[4:])
	stamp := binary.BigEndian.Uint32(b[8:])
	n := int(binary.BigEndian.Uint16(b[12:]))
	kind, index := int(b[14]), int(b[15])
	b = b[videoHeader:]
	if n < 18 || n > relay.MaxPacket-videoHeader || kind > screen {
		return
	}
	count := (n + shardBytes - 1) / shardBytes
	if index == streamShard {
		if len(b) < n {
			return
		}
	} else {
		if count > 3 && (!l.repair.Load() || index == count) || index > count || (index == count && count == 1) {
			return
		}
		size := shardBytes
		if index == count-1 {
			size = n - index*shardBytes
		}
		if len(b) != size {
			return
		}
	}
	w := &l.rx[kind]
	// Expire before inserting this record. A delayed stream read must not
	// resurrect a hole between two room ticks.
	if !w.gap.IsZero() && now.Sub(w.gap) >= reorderLimit {
		w.drain(now, l, deliver)
	}
	delta := int32(serial - w.next)
	if delta < 0 {
		return
	}
	if delta >= windowSize {
		// Bound memory and work even on corrupted sequence jumps.
		clear(w.slots[:])
		w.next = serial
		w.gap = time.Time{}
		l.missing += windowSize
		w.needIDR.Store(true)
		w.requested = false
	}
	s := &w.slots[serial%windowSize]
	if s.complete || s.data != nil && len(s.data) != n {
		return
	}
	if s.arrived.IsZero() {
		s.arrived = now
	}
	if index == streamShard || count == 1 {
		s.data = b[:n:n]
		s.complete = true
	} else {
		if s.data == nil {
			s.data = make([]byte, n)
		}
		if index == count {
			s.parity = b
		} else {
			copy(s.data[index*shardBytes:], b)
			s.mask |= 1 << index
		}
		missing := byte(1<<count-1) &^ s.mask
		if missing != 0 && s.parity != nil && missing&(missing-1) == 0 {
			j := 0
			for missing != 1<<j {
				j++
			}
			dst := s.data[j*shardBytes : min(n, (j+1)*shardBytes)]
			copy(dst, s.parity)
			for k, v := range s.data {
				if k/shardBytes != j && k%shardBytes < len(dst) {
					dst[k%shardBytes] ^= v
				}
			}
			missing = 0
		}
		s.complete = missing == 0
	}
	if s.complete {
		l.transit(stamp, now)
	}
	if w.gap.IsZero() {
		w.gap = now
	}
	w.drain(now, l, deliver)
}

// Hold only an actual hole. A later IDR will resynchronize the H.264
// decoder if a bundle expires. Do not release partial SRTP packets.
func (w *videoWindow) drain(now time.Time, l *mediaPath, deliver func([]byte)) {
	if w.gap.IsZero() {
		return
	}
	for range windowSize {
		s := &w.slots[w.next%windowSize]
		if !s.complete {
			// The oldest observation beyond this hole determines its age.
			// A newer, incomplete picture gets its own full recovery interval.
			w.gap = time.Time{}
			for i := range w.slots {
				at := w.slots[i].arrived
				if !at.IsZero() && (w.gap.IsZero() || at.Before(w.gap)) {
					w.gap = at
				}
			}
			limit := reorderLimit
			if w.requested {
				limit = retryWindow
			}
			if w.gap.IsZero() || now.Sub(w.gap) < limit {
				return
			}
			l.missing++
			w.needIDR.Store(true)
		} else if string(s.data[:4]) == bundleHeader {
			deliver(s.data)
		}
		*s = videoSlot{}
		w.next++
		w.requested = false
	}
	w.gap = time.Time{}
}
