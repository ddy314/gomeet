package meeting

import (
	"encoding/binary"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ddy314/gomeet/internal/relay"
)

// A repair-capable peer can request a short range of missing SRTP packets.
// The relay routes its existing opaque media records. Pion authenticates
// every SRTP packet, including retries, before it reaches a decoder.
const (
	voiceData     = "\xf9GA2"
	voiceRetry    = "\xf9GR2"
	voiceRequest  = "\xf9GN2"
	voiceHeader   = 12 // tag + microphone epoch
	voiceHistory  = 32
	maxGap        = 25 // 500 ms of 20 ms audio
	waitForRepair = 190 * time.Millisecond
	probeInterval = 180 * time.Millisecond
)

type voicePath struct {
	enabled atomic.Bool
	tx      sentVoice
	rx      incomingVoice // owned by the room loop
}

type savedVoice struct {
	packet []byte
	at     time.Time
}

type sentVoice struct {
	mu         sync.Mutex
	epoch      uint64
	slots      [voiceHistory]savedVoice
	latest     uint16
	depth      int
	boostUntil time.Time
	lastReply  time.Time
}

func sequence(packet []byte) uint16 { return binary.BigEndian.Uint16(packet[2:]) }

func voiceRecord(kind string, epoch uint64, size int) []byte {
	b := make([]byte, voiceHeader, size)
	copy(b, kind)
	binary.BigEndian.PutUint64(b[4:], epoch)
	return b
}

func appendVoice(buf, packet []byte) []byte {
	buf = binary.BigEndian.AppendUint16(buf, uint16(len(packet)))
	return append(buf, packet...)
}

func (v *sentVoice) encode(packet []byte, epoch uint64, now time.Time, redundant bool) []byte {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.epoch != epoch {
		clear(v.slots[:])
		v.epoch = epoch
	}
	seq := sequence(packet)

	slot := &v.slots[seq%voiceHistory]
	slot.at = now

	v.latest = seq
	// Keep one-packet repair free of a round trip. Never turn a regular
	// microphone frame into a reliable (video-sized) write.
	n := voiceHeader + 2 + len(packet)
	// Systematic repetition code over encrypted packets. Send the
	// oldest protected packet first so the receiver needs no new codec.
	depth := 1
	if now.Before(v.boostUntil) {
		depth = v.depth
	}
	used := 0
	for redundant && used < depth {
		prior := seq - uint16(used+1)
		f := v.slots[prior%voiceHistory]
		if len(f.packet) < 12 || sequence(f.packet) != prior || now.Sub(f.at) >= 4*frameTime || n+2+len(f.packet) > 740 {
			break
		}
		n += 2 + len(f.packet)
		used++
	}
	out := voiceRecord(voiceData, epoch, n)
	for ; used > 0; used-- {
		out = appendVoice(out, v.slots[(seq-uint16(used))%voiceHistory].packet)
	}
	out = appendVoice(out, packet)
	// History retains the immutable ciphertext already owned by this
	// outgoing record. Pion may reuse its input immediately after return.
	slot.packet = out[len(out)-len(packet):]
	return out
}

// Never remove baseline single-loss protection. Hysteresis prevents
// cycling out of burst protection on one clean report.
func (v *sentVoice) protect(depth int, now time.Time) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if !now.Before(v.boostUntil) || depth >= v.depth {
		v.depth = min(3, max(1, depth))
		v.boostUntil = now.Add(4 * time.Second)
	}
}

// A zero count asks for the recent tail when datagrams go silent. Bound
// both response frequency and bytes, and only ever return this peer's
// own recent ciphertext from the currently open microphone.
func (v *sentVoice) reply(request []byte, epoch uint64, now time.Time) []byte {
	if len(request) < voiceHeader+3 || epoch == 0 {
		return nil
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.epoch != epoch || now.Sub(v.lastReply) < 55*time.Millisecond {
		return nil
	}
	requested := binary.BigEndian.Uint64(request[4:])
	first := binary.BigEndian.Uint16(request[voiceHeader:])
	count := int(request[voiceHeader+2])
	if requested == 0 && count == 0 {
		first = v.latest - 7
	} else if requested != epoch {
		return nil
	}
	if count == 0 {
		count = int(int16(v.latest-first)) + 1
		if count > maxGap {
			first = v.latest - maxGap + 1
			count = maxGap
		}
	}
	if count < 1 || count > maxGap {
		return nil
	}
	b := voiceRecord(voiceRetry, epoch, relay.MaxPacket)
	for i := 0; i < count; i++ {
		seq := first + uint16(i)
		f := v.slots[seq%voiceHistory]
		if len(f.packet) == 0 || sequence(f.packet) != seq || now.Sub(f.at) > 700*time.Millisecond {
			continue
		}
		if len(b)+2+len(f.packet) > relay.MaxPacket {
			break
		}
		b = appendVoice(b, f.packet)
	}
	if len(b) == voiceHeader {
		return nil
	}
	v.lastReply = now
	if len(request) >= reliableMinimum && len(b) < reliableMinimum {
		b = b[:reliableMinimum]
	}
	return b
}

type incomingVoice struct {
	epoch                uint64
	next                 uint16
	started              bool
	pending              map[uint16][]byte
	gap, last, requested time.Time
	attempts             int
}

// Hand packets to Pion in order so a newly arrived packet cannot advance
// playout past the speech we're about to repair. No delay on an intact link.
func (v *incomingVoice) receive(record []byte, now time.Time, deliver func([]byte)) {
	if len(record) < voiceHeader+2 {
		return
	}
	epoch := binary.BigEndian.Uint64(record[4:])
	if epoch == 0 || epoch < v.epoch {
		return
	}
	for b := record[voiceHeader:]; len(b) >= 2; {
		size := int(binary.BigEndian.Uint16(b))
		b = b[2:]
		if size > len(b) || size < 12 || !audioRTP(b[:size]) {
			return
		}
		p := b[:size]
		b = b[size:]
		seq := sequence(p)
		if !v.started || epoch != v.epoch {
			*v = incomingVoice{epoch: epoch, started: true, next: seq}
		}
		delta := int16(seq - v.next)
		if delta < 0 {
			continue
		}
		if delta >= voiceHistory {
			// Beyond the repair horizon: live speech must win.
			v.flush(deliver)
			v.next = seq
		}
		v.last = now
		if seq == v.next {
			deliver(p)
			v.next++
			for v.pending[v.next] != nil {
				deliver(v.pending[v.next])
				delete(v.pending, v.next)
				v.next++
			}
			if len(v.pending) == 0 {
				v.gap = time.Time{}
				v.attempts = 0
			}
			continue
		}
		if v.pending == nil {
			v.pending = make(map[uint16][]byte)
		}
		if len(v.pending) == 0 {
			v.gap = now
		}
		v.pending[seq] = p
	}
}

func (v *incomingVoice) flush(deliver func([]byte)) {
	// Only skip holes, never discard the later frames waiting behind them.
	for i := 0; i < voiceHistory && len(v.pending) != 0; i++ {
		if p := v.pending[v.next]; p != nil {
			deliver(p)
			delete(v.pending, v.next)
		}
		v.next++
	}
	v.gap = time.Time{}
	v.attempts = 0
}

func (v *incomingVoice) check(now time.Time, deliver func([]byte)) []byte {
	if v.last.IsZero() {
		v.last = now
		return nil
	}
	count := 0
	if len(v.pending) > 0 {
		if now.Sub(v.gap) >= waitForRepair {
			v.flush(deliver)
			return nil
		}
		if now.Sub(v.gap) < 10*time.Millisecond || v.attempts >= 2 || now.Sub(v.requested) < 75*time.Millisecond {
			return nil
		}
		for count < maxGap && v.pending[v.next+uint16(count)] == nil {
			count++
		}
		v.attempts++
	} else if now.Sub(v.last) < probeInterval || now.Sub(v.requested) < probeInterval {
		return nil
	}
	v.requested = now
	epoch := v.epoch
	if !v.started {
		epoch = 0
	}
	buf := voiceRecord(voiceRequest, epoch, reliableMinimum)
	buf = binary.BigEndian.AppendUint16(buf, v.next)
	buf = append(buf, byte(count))
	if count == 0 || v.attempts > 1 {
		// The deployed relay puts large media records on the reliable QUIC
		// stream. Use it only on a stalled path or if a fast retry was lost.
		return buf[:reliableMinimum]
	}
	return buf
}

func (r *room) repairMedia(p *peer, data []byte, epoch uint64) {
	q := r.media
	if len(data) > 740 {
		q = r.repairs
	}
	select {
	case q <- queuedMedia{message: message{Type: "media", To: p.ID, Packet: data}, micEpoch: epoch}:
	default: // bounded retries must not block the next live packet
	}
}

func (r *room) receiveMedia(p *peer, packet []byte) {
	if len(packet) >= 4 && string(packet[:4]) == statsTag {
		r.receiveStats(p, packet, time.Now())
		return
	}
	if p.net.enabled.Load() && len(packet) >= 4 {
		now := time.Now()
		switch string(packet[:4]) {
		case videoData:
			p.net.receiveVideo(packet, now, p.link.deliver)
			return
		case pathFeedback:
			r.consumeReport(p, packet, now)
			return
		case voiceData:
			p.net.observeSpeech(packet, now)
		}
	}
	if len(packet) >= voiceHeader && p.voice.enabled.Load() {
		now := time.Now()
		switch string(packet[:4]) {
		case voiceRetry, voiceData:
			if p.Muted && string(packet[:4]) == voiceRetry {
				return
			}
			p.voice.rx.receive(packet, now, p.link.writeIncoming)
			return
		case voiceRequest:
			if r.mic == nil {
				return
			}
			epoch := r.micEpoch.Load()
			if reply := p.voice.tx.reply(packet, epoch, now); reply != nil {
				r.vq.protect(now)
				if p.net.enabled.Load() {
					p.voice.tx.protect(int(packet[voiceHeader+2])+1, now)
				}
				r.repairMedia(p, reply, epoch)
			}
			return
		}
	}
	p.link.deliver(packet)
}

func (r *room) checkSpeech(now time.Time) {
	for _, p := range r.peers {
		if p.Muted || !p.voice.enabled.Load() || p.status() != Connected {
			continue
		}
		if req := p.voice.rx.check(now, p.link.writeIncoming); req != nil {
			r.vq.protect(now)
			r.repairMedia(p, req, 0)
		}
	}
}

// QUIC may block SendDatagram when its internal queue is full. Keep
// receiving and handling local controls even while a write is waiting.
// Stream-based recovery has a separate writer so it can't hold up live
// datagrams. Closing the underlying connection wakes all writers.
func (r *room) sendMedia(queue <-chan queuedMedia) {
	for {
		select {
		case <-r.ctx.Done():
			return
		case m := <-queue:
			if !m.current(r) {
				continue
			}
			if err := r.session.writeMedia(r.conn, m.message); err != nil {
				r.conn.Close()
				return
			}
		}
	}
}
