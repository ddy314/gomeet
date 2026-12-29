package meeting

import (
	"bytes"
	"context"
	"encoding/binary"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ddy314/gomeet/internal/relay"
	"golang.org/x/time/rate"
)

// Pion SRTP writes into a 1492-byte buffer. Keep single RTP packets
// small, then bundle encrypted slices up to the room record size. The
// legacy relay uses JSON size and v2 uses encrypted packet length, so
// pad short tails to prevent them racing past the frame's first slice.
// Voice and ICE continue using independent low-latency datagrams.
const (
	reliableMinimum = relay.OrderedMinimum
	videoPT         = 102
	videoMTU        = 1240
	bundleHeader    = "\xf9GV1"
)

type bundler struct {
	mu   sync.Mutex
	buf  []byte
	done <-chan struct{}
}

func (b *bundler) add(packet []byte, flush bool, done <-chan struct{}, send func([]byte)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.done != done {
		b.done, b.buf = done, nil // discard a partial frame on restart
	}
	if len(packet)+2+len(bundleHeader) > relay.MaxPacket {
		return
	}
	if len(b.buf)+2+len(packet) > relay.MaxPacket {
		b.flush(send)
	}
	if b.buf == nil {
		b.buf = append(make([]byte, 0, relay.MaxPacket), bundleHeader...)
	}
	b.buf = binary.BigEndian.AppendUint16(b.buf, uint16(len(packet)))
	b.buf = append(b.buf, packet...)
	if flush {
		b.flush(send)
	}
}

func (b *bundler) flush(send func([]byte)) {
	if len(b.buf) < reliableMinimum {
		b.buf = b.buf[:reliableMinimum]
	}
	send(b.buf)
	b.buf = nil
}

// Skip only byte-identical repeats. SRTP still authenticates each new packet.
func (l *roomLink) writeIncoming(packet []byte) {
	// Keep one complete repair burst plus control packets in reserve.
	if len(packet) >= 12 && packet[0]>>6 == 2 && packet[1]&127 == videoPT && l.incoming.Count() >= 128 {
		return
	}
	audio := audioRTP(packet)
	if audio && bytes.Equal(l.lastAudio, packet) {
		return
	}
	if _, err := l.incoming.Write(packet, nil); err == nil && audio {
		l.lastAudio = append(l.lastAudio[:0], packet...)
	}
}

func (l *roomLink) deliver(packet []byte) {
	if len(packet) < len(bundleHeader) || string(packet[:len(bundleHeader)]) != bundleHeader {
		l.writeIncoming(packet)
		return
	}
	packet = packet[len(bundleHeader):]
	for len(packet) >= 2 {
		size := int(binary.BigEndian.Uint16(packet))
		packet = packet[2:]
		if size < 12 || size > len(packet) {
			return
		}
		l.writeIncoming(packet[:size])
		packet = packet[size:]
	}
}

// Keep potentially blocking video writes out of the room loop. The
// dedicated writer shares the ordered stream with control, but never
// takes the datagram path used by speech.
type videoMessage struct {
	message
	peer context.Context
	done <-chan struct{}
}

func (m videoMessage) current() bool {
	select {
	case <-m.done:
		return false
	case <-m.peer.Done():
		return false
	default:
		return true
	}
}

type videoQueue struct {
	pending        chan videoMessage
	space          chan struct{}
	pace           *rate.Limiter
	protectedUntil atomic.Int64
}

// Briefly reduce video traffic while speech is missing. Keep the same
// encoder and screen permission; queued pixels are replaced upstream.
func (q *videoQueue) protect(now time.Time) {
	q.protectedUntil.Store(now.Add(1500 * time.Millisecond).UnixMilli())
}

func (q *videoQueue) start(ctx context.Context, send func(message) error, fail func()) {
	q.pending = make(chan videoMessage, 36)
	q.space = make(chan struct{}, 1)
	q.pace = rate.NewLimiter(260, 18)
	reduced := rate.NewLimiter(95, 5)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case m := <-q.pending:
				select {
				case q.space <- struct{}{}:
				default:
				}
				if !m.current() {
					continue
				}
				if q.pace.Wait(ctx) != nil {
					return
				}
				if time.Now().UnixMilli() < q.protectedUntil.Load() && reduced.Wait(ctx) != nil {
					return
				}
				if !m.current() {
					continue
				}
				if send(m.message) != nil {
					fail()
					return
				}
			}
		}
	}()
}

// Reserve room for one packet from each of the two video publishers
// across all peers. Wait *before* entering Pion, never in its SRTP writer.
func (q *videoQueue) wait(ctx context.Context) bool {
	for len(q.pending) > cap(q.pending)-2*(MaxMembers-1) {
		select {
		case <-ctx.Done():
			return false
		case <-q.space:
		}
	}
	return ctx.Err() == nil
}

type queuedMedia struct {
	message
	micEpoch        uint64
	soundGeneration uint32 // zero for voice, ICE and other control packets
}

func (m queuedMedia) current(r *room) bool {
	if m.micEpoch != 0 && m.micEpoch != r.micEpoch.Load() {
		return false
	}
	return m.soundGeneration == 0 || m.soundGeneration == r.soundGeneration.Load()
}

func (r *room) packetWriter(ctx context.Context, id string, soundID *atomic.Uint32, unreliable bool, p *peer) func([]byte) {
	var pack [2]bundler
	var sound soundBundle
	var repair speechRepair
	return func(packet []byte) {
		if len(packet) >= 12 && packet[0]>>6 == 2 && packet[1]&127 == videoPT {
			kind := camera
			if p != nil && binary.BigEndian.Uint32(packet[8:]) == p.screenID.Load() {
				kind = screen
			}
			done, _ := r.video[kind].done.Load().(<-chan struct{})
			pack[kind].add(packet, packet[1]&128 != 0, done, func(b []byte) {
				msg := videoMessage{message{Type: "media", To: id, Packet: b}, ctx, done}
				select {
				case r.vq.pending <- msg:
				default: // never delay audio when the transport is congested
				}
			})
			return
		}
		owned := false
		var generation uint32
		var epoch uint64
		if audioRTP(packet) {
			if binary.BigEndian.Uint32(packet[8:]) == soundID.Load() {
				generation = r.soundGeneration.Load()
				batch := r.soundBatch.Load()
				packet = sound.add(packet, batch, generation)
				owned = batch > 1
				if len(packet) == 0 {
					return
				}
			} else {
				epoch = r.micEpoch.Load()
				if p != nil && p.voice.enabled.Load() {
					packet = p.voice.tx.encode(packet, epoch, time.Now(), unreliable)
					owned = true
				} else if unreliable {
					before := len(packet)
					packet = repair.wrap(packet, epoch, time.Now())
					owned = len(packet) > before // wrap allocated a new bundle
				}
			}
		}
		if !owned {
			packet = append([]byte(nil), packet...)
		}
		select {
		case r.media <- queuedMedia{message: message{Type: "media", To: id, Packet: packet}, soundGeneration: generation, micEpoch: epoch}:
		default:
		}
	}
}

// Reserve a 20ms audio packet per member and stream, plus ICE/RTCP, below
// the original 400 messages/second admission limit of the room server.
func (r *room) rebalance() {
	count := max(1, len(r.peers))
	budget := 370 - 50*count
	batch := 1
	if count >= 3 {
		batch = 3
	}
	if count >= 5 {
		batch = 5
	}
	r.soundBatch.Store(int32(batch))
	if r.soundSharing {
		budget -= (50*count + batch - 1) / batch
	}
	r.vq.pace.SetLimitAt(time.Now(), rate.Limit(max(30, budget)))
	for _, v := range r.sources {
		if v != nil {
			v.resize(count, r.sources[0] != nil && r.sources[1] != nil)
		}
	}
}

// In larger meetings aggregate only the independent computer audio track.
// Discard pending fragments when sharing ends or restarts. A fresh sound
// source must never send tail samples belonging to an earlier selection.
type soundBundle struct {
	generation uint32
	count      int32
	buf        []byte
}

func (b *soundBundle) add(packet []byte, batch int32, generation uint32) []byte {
	if b.generation != generation || batch <= 1 || len(b.buf)+len(packet)+2 > relay.MaxPacket {
		*b = soundBundle{generation: generation}
	}
	if batch <= 1 {
		return packet
	}
	if b.count == 0 {
		b.buf = append(b.buf, bundleHeader...)
	}
	b.buf = binary.BigEndian.AppendUint16(b.buf, uint16(len(packet)))
	b.buf = append(b.buf, packet...)
	b.count++
	if b.count < batch {
		return nil
	}
	buf := b.buf
	b.count, b.buf = 0, nil
	return buf
}
