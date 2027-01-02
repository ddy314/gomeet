package meeting

import (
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
	videoMTU        = 1320 // fit three SRTP packets with 42 bytes of headroom each
	bundleHeader    = "\xf9GV1"
)

// The sender owns a tagged slab until synchronous Conn.Send returns.
// Incoming packets, in contrast, can outlive a delivery callback.
type videoSlab [relay.MaxPacket]byte

var videoSlabs = sync.Pool{New: func() any { return new(videoSlab) }}

type bundler struct {
	tagged bool
	mu     sync.Mutex
	buf    []byte
	done   <-chan struct{}
}

func (b *bundler) add(packet []byte, flush, tagged bool, done <-chan struct{}, send func([]byte)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.done != done || b.tagged != tagged {
		b.tagged = tagged
		b.done, b.buf = done, nil // discard a partial frame on restart
	}
	offset := 0
	if tagged {
		offset = videoHeader
	}
	if len(packet)+2+len(bundleHeader)+offset > relay.MaxPacket {
		return
	}
	if len(b.buf)+2+len(packet) > relay.MaxPacket {
		b.flush(send)
	}
	if b.buf == nil {
		if tagged {
			b.buf = videoSlabs.Get().(*videoSlab)[:offset]
		} else {
			b.buf = make([]byte, 0, relay.MaxPacket)
		}
		b.buf = append(b.buf, bundleHeader...)
	}
	b.buf = binary.BigEndian.AppendUint16(b.buf, uint16(len(packet)))
	b.buf = append(b.buf, packet...)
	if flush {
		b.flush(send)
	}
}

func (b *bundler) flush(send func([]byte)) {
	if !b.tagged && len(b.buf) < reliableMinimum {
		b.buf = b.buf[:reliableMinimum]
	}
	send(b.buf)
	b.buf = nil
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
// video writer paces datagrams and stream records independently of speech.
type videoMessage struct {
	path    *mediaPath
	kind    int
	fast    bool
	created time.Time
	message
	peer context.Context
	done <-chan struct{}
}

func (m videoMessage) recycle() {
	if m.path != nil {
		videoSlabs.Put((*videoSlab)(m.Packet[:relay.MaxPacket]))
	}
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
	// Room goroutine only. Limit requests across viewers/tracks.
	nextNACK       time.Time
	nextTail       time.Time
	retries        chan queuedMedia
	nextIDR        [2]time.Time
	nextRepair     time.Time
	pressure       atomic.Int32
	writeTime      atomic.Int64
	bytes          *rate.Limiter
	pending        chan videoMessage
	space          chan struct{}
	pace           *rate.Limiter
	sharing        atomic.Bool
	protectedUntil atomic.Int64
	stalledUntil   atomic.Int64
}

// Protect speech retransmissions. Do not put a second packet limiter
// in front of a screen share, even when the camera uses the same queue.
func (q *videoQueue) protect(now time.Time) {
	q.protectedUntil.Store(now.Add(1500 * time.Millisecond).UnixMilli())
}

func (q *videoQueue) reduceCamera(now time.Time) bool {
	return !q.sharing.Load() && now.UnixMilli() < q.protectedUntil.Load()
}

func (q *videoQueue) start(ctx context.Context, send func(message) error, fail func()) {
	// Two concurrent publishers can each flush twice per peer on the
	// final RTP packet (the previous full bundle, then its marker).
	q.retries = make(chan queuedMedia, 6) // one encrypted record, split for QUIC
	q.pending = make(chan videoMessage, 8+4*(MaxMembers-1))
	q.space = make(chan struct{}, 2)
	q.pace = rate.NewLimiter(260, 18)
	q.bytes = rate.NewLimiter(1000000, 32000)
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
				if err := q.write(ctx, m, reduced, send); err != nil {
					if ctx.Err() == nil {
						fail()
					}
					return
				}
			}
		}
	}()
}

func (q *videoQueue) write(ctx context.Context, m videoMessage, reduced *rate.Limiter, send func(message) error) error {
	defer m.recycle()
	if !m.current() {
		return nil
	}
	beforePace := time.Now()
	if err := q.pace.Wait(ctx); err != nil {
		return err
	}
	if q.reduceCamera(time.Now()) {
		if err := reduced.Wait(ctx); err != nil {
			return err
		}
	}
	if !m.current() {
		return nil
	}
	size := len(m.Packet)
	if m.path != nil && !m.fast {
		size = max(size, reliableMinimum) // include stream padding
	}
	if err := q.bytes.WaitN(ctx, size); err != nil {
		return err
	}
	if !m.current() {
		return nil
	}
	start := time.Now()
	if !m.created.IsZero() && start.Sub(m.created) > 85*time.Millisecond {
		q.pressure.Add(1)
	}
	err := q.transmit(m, send)
	// Exclude both local pacers from the transport's busy time.
	busy := time.Since(start)
	q.writeTime.Add(int64(busy))
	// Even with idle local pacers, a blocked ordered stream can accumulate
	// several hundred ms of obsolete pictures. Bound the work ahead of
	// capture without discarding any H.264 references or changing the preset.
	if m.kind == screen && busy >= time.Second/30 {
		q.stalledUntil.Store(start.Add(busy + time.Second).UnixMilli())
	}
	if m.kind == screen && m.path != nil {
		m.path.screenPace.Add(int64(start.Sub(beforePace)))
		m.path.screenWrite.Add(int64(busy))
	}
	return err
}

// Queue about one 30 fps interval at the tighter of the two pacers.
// At 325 kB/s eight full records would wait over 100 ms on our own
// byte limiter, falsely signalling congestion on every large keyframe.
// Leave burst space for both tracks so Pion never blocks speech.
func (q *videoQueue) backlog(now time.Time) int {
	if q.sharing.Load() && now.UnixMilli() < q.stalledUntil.Load() {
		return 1
	}
	limit := int(q.pace.Limit())
	if q.reduceCamera(now) {
		limit = min(limit, 95)
	}
	return max(1, min(8, limit/30, int(q.bytes.Limit())/relay.MaxPacket/30))
}

func (q *videoQueue) wait(ctx context.Context) bool {
	for len(q.pending) > 1 && len(q.pending) > q.backlog(time.Now()) {
		select {
		case <-ctx.Done():
			return false
		case <-q.space:
		}
	}
	return ctx.Err() == nil
}

type queuedMedia struct {
	// A queued video repair must not survive encoder cancellation.
	videoEnd <-chan struct{}
	expires  time.Time
	message
	micEpoch        uint64
	soundGeneration uint32 // zero for voice, ICE and other control packets
}

func (m queuedMedia) current(r *room) bool {
	if !m.expires.IsZero() {
		select {
		case <-m.videoEnd:
			return false
		default:
		}
		if time.Now().After(m.expires) {
			return false
		}
	}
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
			tagged := p != nil && p.net.enabled.Load()
			pack[kind].add(packet, packet[1]&128 != 0, tagged, done, func(b []byte) {
				msg := videoMessage{message: message{Type: "media", To: id, Packet: b}, peer: ctx, done: done, created: time.Now(), kind: kind}
				if tagged {
					msg.path = &p.net
					// Small screen deltas still depend on the previous large
					// picture. Never let them overtake it via QUIC datagrams.
					msg.fast = kind == camera && r.video[kind].fast.Load()
				}
				select {
				case r.vq.pending <- msg:
				default: // never delay audio when the transport is congested
					msg.recycle()
					r.vq.pressure.Add(3)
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
	r.vq.sharing.Store(r.sources[screen] != nil)
	// Reserve up to 25 path reports/s across the room and leave the
	// remaining headroom for ICE, keyframe requests and speech repair.
	budget := 345 - 50*count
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
	total := 0
	for _, v := range r.sources {
		if v != nil {
			budget := v.resize(count, r.sources[camera] != nil && r.sources[screen] != nil, r.control.level)
			total += budget * count
		}
	}
	// Leave headroom for SRTP, IDRs and rate-control excursions. QUIC still
	// controls the actual connection. The byte budget only paces video.
	r.vq.bytes.SetLimit(rate.Limit(max(160000, total*13/80)))
	// Let a single desktop stream use idle tokens for one IDR.
	// Stay below the relay's 64-record queue and keep the long-term
	// packet and byte limits. Multiple viewers retain the smaller burst.
	packets, bytes := 18, 32000
	if count == 1 && r.sources[screen] != nil {
		packets, bytes = 40, min(144000, total/40)
	}
	r.vq.pace.SetBurst(packets)
	r.vq.bytes.SetBurst(bytes)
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
