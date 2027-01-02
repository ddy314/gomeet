package meeting

import (
	"encoding/binary"
	"sync"
	"time"
)

// v4 control only. Retransmissions reuse GD3 serials and the exact SRTP
// ciphertext. No changes to the relay, the Pion replay window or old peers.
const (
	videoRequest  = "\xf9GN4"
	requestBundle = 0
	requestIDR    = 1
	announceTail  = 2
	tailIdle      = 45 * time.Millisecond
	requestSize   = 10 // tag, track, operation, big-endian bundle serial
	retryWindow   = 90 * time.Millisecond
	repairAge     = 160 * time.Millisecond
	requestDelay  = 8 * time.Millisecond
	idrInterval   = 350 * time.Millisecond
)

// One producer (paced video writer), one consumer (room loop). Slots own
// their ciphertext because transmit reuses its slab to construct parity.
type videoHistory struct {
	mu        sync.Mutex
	items     [windowSize]sentBundle
	latest    uint32
	announced bool
}
type sentBundle struct {
	id     uint32
	at     time.Time
	end    <-chan struct{}
	packet []byte
}

func (h *videoHistory) save(id uint32, m videoMessage, now time.Time) {
	h.mu.Lock()
	// A datagram tail probe can pass the very stream record it
	// announces. Only probe a stream tail once its write completes.
	h.latest, h.announced = id, m.Packet[15] == streamShard
	item := &h.items[id%windowSize]
	*item = sentBundle{id: id, at: now, end: m.done, packet: append(item.packet[:0], m.Packet...)}
	h.mu.Unlock()
}

func (h *videoHistory) written(id uint32) {
	h.mu.Lock()
	if h.latest == id {
		h.items[id%windowSize].at = time.Now()
		h.announced = false
	}
	h.mu.Unlock()
}

// After a quiet interval report the last sent serial once. A lost final
// single-shard delta has no parity and no successor to expose the hole.
func (h *videoHistory) tail(now time.Time) (uint32, bool, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	item := &h.items[h.latest%windowSize]
	age := now.Sub(item.at)
	if h.announced || item.packet == nil || age < tailIdle || age >= repairAge {
		return 0, false, false
	}
	h.announced = true
	select {
	case <-item.end:
		return 0, false, false
	default:
		return item.id, item.packet[15] == streamShard, true
	}
}

func videoRequestPacket(kind, op int, id uint32) []byte {
	b := append([]byte(videoRequest), byte(kind), byte(op))
	return binary.BigEndian.AppendUint32(b, id)
}

// First allow reordering and XOR recovery. Only give a hole the longer
// wait when we actually asked for it. Never keep extending its deadline.
func (r *room) requestVideoRepair(p *peer, now time.Time) {
	for kind := range p.net.rx {
		w := &p.net.rx[kind]
		if p.net.enabled.Load() && r.sources[kind] != nil && !now.Before(r.vq.nextTail) {
			if last, ordered, ok := p.net.cache[kind].tail(now); ok {
				r.vq.nextTail = now.Add(100 * time.Millisecond)
				probe := videoRequestPacket(kind, announceTail, last)
				if ordered {
					probe = append(probe, make([]byte, reliableMinimum-requestSize)...)
				}
				r.repairMedia(p, probe, 0)
			}
		}
		pic := p.video[kind].Load()
		if pic == nil {
			w.needIDR.Store(false)
			continue
		}
		if (w.needIDR.Load() || pic.refresh.Load()) && !now.Before(w.nextRequest) {
			pic.refresh.Store(false)
			w.needIDR.Store(false)
			w.nextRequest = now.Add(idrInterval)
			r.repairMedia(p, videoRequestPacket(kind, requestIDR, 0), 0)
		}
		if !p.net.enabled.Load() || w.gap.IsZero() || w.requested || now.Before(r.vq.nextNACK) {
			continue
		}
		age := now.Sub(w.gap)
		if age < requestDelay || age >= reorderLimit {
			continue
		}
		// Never let a blocked send queue enlarge the receive window.
		select {
		case r.media <- queuedMedia{message: message{Type: "media", To: p.ID, Packet: videoRequestPacket(kind, requestBundle, w.next)}, expires: now.Add(20 * time.Millisecond)}:
			w.requested = true
			r.vq.nextNACK = now.Add(100 * time.Millisecond)
		default:
		}
	}
}

func (r *room) receiveVideoRequest(p *peer, b []byte, now time.Time) bool {
	if len(b) < 4 || string(b[:4]) != videoRequest {
		return false
	}
	// Old peers ignore padded announcements. Only the tail operation
	// may be padded to select the reliable lane.
	orderedTail := len(b) == reliableMinimum && b[5] == announceTail
	if !p.net.repair.Load() || (len(b) != requestSize && !orderedTail) || b[4] > screen {
		return true
	}
	kind := int(b[4])
	if b[5] == announceTail {
		if p.net.enabled.Load() && p.video[kind].Load() != nil {
			w := &p.net.rx[kind]
			id := binary.BigEndian.Uint32(b[6:])
			if id-w.next < windowSize {
				slot := &w.slots[id%windowSize]
				if slot.arrived.IsZero() {
					slot.arrived = now
				}
				if w.gap.IsZero() {
					w.gap = now
				}
			}
		}
		return true
	}
	src := r.sources[kind]
	if src == nil {
		return true
	}
	switch b[5] {
	case requestIDR:
		// IDRs benefit every viewer. Coalesce requests across the room.
		if !now.Before(r.vq.nextIDR[kind]) {
			r.vq.nextIDR[kind] = now.Add(idrInterval)
			if kind == screen {
				p.diagnostics.refresh++
			}
			src.requestIDR()
		}
	case requestBundle:
		if p.net.enabled.Load() && !now.Before(r.vq.nextRepair) && now.UnixMilli() >= r.vq.protectedUntil.Load() {
			id := binary.BigEndian.Uint32(b[6:])
			r.resendBundle(p, kind, id, now)
		}
	}
	return true
}

// Bypass a blocked reliable stream with up to six small datagrams. Charge
// each one against the video pacer. Speech repair always takes priority.
func (r *room) resendBundle(p *peer, kind int, id uint32, now time.Time) {
	history := &p.net.cache[kind]
	history.mu.Lock()
	defer history.mu.Unlock()
	item := &history.items[id%windowSize]
	if item.id != id || item.packet == nil || now.Sub(item.at) > repairAge {
		return
	}
	select {
	case <-item.end:
		return
	default:
	}
	body := item.packet[videoHeader:]
	count := (len(body) + shardBytes - 1) / shardBytes
	if len(r.media) != 0 || len(r.vq.retries) != 0 || cap(r.vq.retries) < count {
		return
	}
	if !r.vq.pace.AllowN(now, count) || !r.vq.bytes.AllowN(now, len(body)+count*videoHeader) {
		return
	}
	r.vq.nextRepair = now.Add(100 * time.Millisecond)
	for i := 0; i < count; i++ {
		part := body[i*shardBytes : min(len(body), (i+1)*shardBytes)]
		b := make([]byte, videoHeader+len(part))
		copy(b, item.packet[:videoHeader])
		b[15] = byte(i)
		copy(b[videoHeader:], part)
		select {
		case r.vq.retries <- queuedMedia{message: message{Type: "media", To: p.ID, Packet: b}, videoEnd: item.end, expires: now.Add(20 * time.Millisecond)}:
		default:
			return
		}
	}
}
