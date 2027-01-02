package meeting

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ddy314/gomeet/internal/capture"
	"github.com/ddy314/gomeet/internal/relay"
	"github.com/ddy314/gomeet/internal/relaytest"
	"github.com/ddy314/gomeet/internal/vcodec"
	"golang.org/x/time/rate"
)

func repairRoom() (*room, *peer) {
	r := &room{media: make(chan queuedMedia, 64)}
	r.vq.retries = make(chan queuedMedia, 6)
	r.vq.pace = rate.NewLimiter(260, 18)
	r.vq.bytes = rate.NewLimiter(1000000, 32000)
	p := &peer{}
	p.net.enabled.Store(true)
	p.net.repair.Store(true)
	p.video[screen].Store(&Picture{})
	r.sources[screen] = &publisher{}
	return r, p
}

func emitBundles(t *testing.T, r *room, p *peer, size int, fast bool, end <-chan struct{}) (body []byte, wire [][]byte) {
	t.Helper()
	body = bytes.Repeat([]byte{0xaa}, size)
	copy(body, bundleHeader)
	body[4] = byte(p.net.tx[screen])
	slab := new(videoSlab)
	copy(slab[videoHeader:], body)
	m := videoMessage{path: &p.net, kind: screen, fast: fast, created: time.Now(), message: message{Packet: slab[:videoHeader+size]}, peer: t.Context(), done: end}
	if err := r.vq.transmit(m, func(m message) error { wire = append(wire, bytes.Clone(m.Packet)); return nil }); err != nil {
		t.Fatal(err)
	}
	clear(slab[:])
	return
}

func dequeueVideo(t *testing.T, r *room, op byte) []byte {
	t.Helper()
	select {
	case q := <-r.media:
		if len(q.Packet) != requestSize || q.Packet[5] != op {
			t.Fatal("bad video request", q.Packet)
		}
		return q.Packet
	default:
		t.Fatal("missing video request")
	}
	return nil
}

// Drop all shards of a small picture, or delay an ordered record behind
// another stream write. The same 40 ms round trip misses the old deadline.
func TestVideoRepairLostReference(t *testing.T) {
	for _, n := range []int{72, 1537, 4080} {
		sender, tx := repairRoom()
		viewer, rx := repairRoom()
		want, first := emitBundles(t, sender, tx, n, n < 2000, nil)
		next, second := emitBundles(t, sender, tx, 38, true, nil)
		start := time.Now()
		var legacy mediaPath
		var old, got [][]byte
		receive := func(b []byte) { got = append(got, b) }
		for _, b := range second {
			legacy.receiveVideo(b, start, func(b []byte) { old = append(old, b) })
			rx.net.receiveVideo(b, start, receive)
		}
		viewer.requestVideoRepair(rx, start.Add(time.Millisecond))
		if len(viewer.media) != 0 {
			t.Fatal("did not allow brief reordering")
		}
		viewer.requestVideoRepair(rx, start.Add(10*time.Millisecond))
		nack := dequeueVideo(t, viewer, requestBundle)
		sender.receiveVideoRequest(tx, nack, start.Add(30*time.Millisecond))
		legacy.rx[screen].drain(start.Add(30*time.Millisecond), &legacy, func(b []byte) { old = append(old, b) })
		if legacy.missing != 1 || len(old) != 1 || !bytes.Equal(old[0], next) {
			t.Fatal("legacy reference not lost as expected")
		}
		count := len(sender.vq.retries)
		if count != (n+shardBytes-1)/shardBytes {
			t.Fatal("unexpected retry count", count)
		}
		for range count {
			b := (<-sender.vq.retries).Packet
			if len(b) > 740 {
				t.Fatal("retry queued behind stream")
			}
			rx.net.receiveVideo(b, start.Add(50*time.Millisecond), receive)
		}
		for _, b := range first {
			rx.net.receiveVideo(b, start.Add(65*time.Millisecond), receive)
		}
		if len(got) != 2 || !bytes.Equal(got[0], want) || !bytes.Equal(got[1], next) || rx.net.missing != 0 {
			t.Fatal("delayed, duplicated or corrupt repair", n)
		}
		t.Logf("%d B, simulated RTT 40 ms: old missing=%d, repaired missing=%d, delivered at +50 ms", n, legacy.missing, rx.net.missing)
	}
}

func TestVideoRepairTailDeadlineAndIDR(t *testing.T) {
	sender, tx := repairRoom()
	viewer, rx := repairRoom()
	_, old := emitBundles(t, sender, tx, 100, true, nil)
	now := time.Now().Add(50 * time.Millisecond)
	sender.requestVideoRepair(tx, now)
	viewer.receiveVideoRequest(rx, dequeueVideo(t, sender, announceTail), now)
	viewer.requestVideoRepair(rx, now.Add(10*time.Millisecond))
	dequeueVideo(t, viewer, requestBundle) // NACK itself also lost
	rx.net.receiveVideo(old[0], now.Add(91*time.Millisecond), func([]byte) { t.Fatal("revived expired record") })
	viewer.requestVideoRepair(rx, now.Add(100*time.Millisecond))
	req := dequeueVideo(t, viewer, requestIDR)
	ctrl := new(vcodec.Control)
	changes, stop := vcodec.ListenControl(vcodec.WithControl(context.Background(), ctrl))
	defer stop()
	src := sender.sources[screen]
	src.control.Store(ctrl)
	src.adjust = make(chan vcodec.Options, 1)
	src.opts = options(screen, FullHD, 1, false)
	sender.receiveVideoRequest(tx, req, now.Add(120*time.Millisecond))
	select {
	case u := <-changes:
		if !u.Key || u.Bitrate != src.opts.Bitrate {
			t.Fatal("wrong encoder update", u)
		}
	default:
		t.Fatal("missing IDR command")
	}
	sender.receiveVideoRequest(tx, req, now.Add(170*time.Millisecond))
	if len(changes) != 0 || rx.net.missing != 1 {
		t.Fatal("keyframe storm or expired bundle resurrected")
	}
}

func TestVideoRepairPriority(t *testing.T) {
	r, p := repairRoom()
	done := make(chan struct{})
	_, _ = emitBundles(t, r, p, 100, true, done)
	now := time.Now()
	nack := videoRequestPacket(screen, requestBundle, 0)
	p.net.repair.Store(false)
	r.receiveVideoRequest(p, nack, now)
	p.net.repair.Store(true)
	r.receiveVideoRequest(p, nack, now.Add(repairAge+time.Millisecond))
	r.vq.protect(now)
	r.receiveVideoRequest(p, nack, now)
	r.vq.protectedUntil.Store(0)
	r.media <- queuedMedia{}
	r.receiveVideoRequest(p, nack, now)
	if len(r.vq.retries) != 0 {
		t.Fatal("sent unnegotiated, stale or lower-priority video")
	}
	<-r.media
	r.receiveVideoRequest(p, nack, now)
	close(done)
	if len(r.vq.retries) != 1 || (<-r.vq.retries).current(r) {
		t.Fatal("repair survived screen stop")
	}
}

func TestFastFeedbackProtectsSpeech(t *testing.T) {
	r, p := repairRoom()
	r.sources[camera] = &publisher{kind: camera}
	start := time.Now()
	for i := 0; i < 2; i++ {
		p.net.video = 12
		p.net.burst = 3
		p.net.lost = 3
		p.net.packets = 2
		now := start.Add(time.Duration(i) * reportPeriod)
		if i > 0 && p.net.report(now.Add(-time.Millisecond)) != nil {
			t.Fatal("unbounded reporting")
		}
		b := p.net.report(now)
		if len(b) != feedbackSize || binary.BigEndian.Uint32(b[4:]) != uint32(i+1) {
			t.Fatal("missing early feedback")
		}
		r.consumeReport(p, b, now)
		if !r.control.remote || r.vq.protectedUntil.Load() <= now.UnixMilli() {
			t.Fatal("did not protect voice burst")
		}
		if r.control.sample(now, r.control.remote) != (i == 1) {
			t.Fatal("wrong hysteresis")
		}
		r.control.remote = false
		r.consumeReport(p, b, now.Add(50*time.Millisecond))
		if r.control.remote {
			t.Fatal("accepted duplicate feedback")
		}
	}
	if reportPeriod > 100*time.Millisecond || r.control.level != 1 {
		t.Fatal("slow adaptation")
	}
}

// Recover one encrypted bundle via retransmission, then inject a loss
// burst covering a periodic keyframe to exercise IDR recovery.
func TestLocalVideoRepair(t *testing.T) {
	if !vcodec.Available() {
		t.Skip("requires local encoder")
	}
	server := relaytest.Start(t)
	var lost atomic.Uint32
	var armed, discard, dropNextKey atomic.Bool
	var lostAt atomic.Int64
	var retransmitted, requested, refresh atomic.Int64
	a := start(t, Config{Server: server, Create: true, Name: "A", MicOn: true}, 450, 900, func(s *Session) {
		s.capture = func(ctx context.Context, _ capture.Source, fps int, emit func(*image.RGBA)) error {
			paintFrames(ctx, fps, image.Pt(640, 360), false, emit)
			return nil
		}
		s.encode = func(ctx context.Context, o vcodec.Options, frames <-chan *image.RGBA, emit func([]byte)) error {
			o.Encoder = softwareEncoder()
			return vcodec.Encode(ctx, o, frames, func(data []byte) {
				// Lose the IDR itself. Dropping an arbitrary delta just
				// before a periodic keyframe can legitimately avoid PLI.
				if keyUnit(data) && dropNextKey.CompareAndSwap(true, false) {
					armed.Store(true)
				}
				emit(data)
			})
		}
		s.writeMedia = func(c *relay.Conn, m message) error {
			b := m.Packet
			if len(b) >= videoHeader && string(b[:4]) == videoData && b[14] == screen {
				id := binary.BigEndian.Uint32(b[4:])
				if id != 0 && armed.CompareAndSwap(true, false) {
					lost.Store(id)
					lostAt.Store(time.Now().UnixNano())
					return nil
				}
				// x264 can emit consecutive IDRs when the GOP and forced
				// wall-clock timers are slightly out of phase. Drop a burst
				// to leave no fresh reference during the second incident.
				if discard.Load() && time.Now().UnixNano()-lostAt.Load() < int64(120*time.Millisecond) {
					return nil
				}
				if id != 0 && id == lost.Load() {
					if discard.Load() || requested.Load() == 0 {
						return nil
					}
					retransmitted.CompareAndSwap(0, time.Now().UnixNano())
				}
			}
			return c.Send(m)
		}
	})
	defer a.stop(t)
	initial := a.wait(t, func(s State) bool { return !s.Self.Muted })
	b := start(t, Config{Server: server, Input: initial.Invite.Code, Name: "B", MicOn: true}, 900, 450, func(s *Session) {
		s.writeMedia = func(c *relay.Conn, m message) error {
			v := m.Packet
			if len(v) == requestSize && string(v[:4]) == videoRequest && v[4] == screen {
				if v[5] == requestBundle && binary.BigEndian.Uint32(v[6:]) == lost.Load() {
					requested.CompareAndSwap(0, time.Now().UnixNano())
				}
				if v[5] == requestIDR && discard.Load() {
					refresh.CompareAndSwap(0, time.Now().UnixNano())
				}
			}
			return c.Send(m)
		}
	})
	defer b.stop(t)
	a.waitAudio(t)
	b.waitAudio(t)
	a.Share(capture.Source{}, Smooth, false)
	pic := b.wait(t, func(s State) bool { return len(s.Others) == 1 && s.Others[0].Screen != nil }).Others[0].Screen
	waitFrame(t, pic, false)
	before := b.heard.Load()
	for _, drop := range []bool{false, true} {
		time.Sleep(240 * time.Millisecond)
		discard.Store(drop)
		start := time.Now()
		if drop {
			dropNextKey.Store(true)
		} else {
			armed.Store(true)
		}
		for time.Since(start) < 3*time.Second {
			if drop && refresh.Load() > 0 || !drop && retransmitted.Load() > 0 {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		if drop && refresh.Load() == 0 || !drop && retransmitted.Load() == 0 {
			t.Fatalf("failed to recover discard=%v id=%d nack=%d retry=%d pli=%d", drop, lost.Load(), requested.Load(), retransmitted.Load(), refresh.Load())
		}
		at := retransmitted.Load()
		if drop {
			at = refresh.Load()
		}
		t.Logf("time from first dropped packet to repair action, burst=%v: %v", drop, time.Duration(at-lostAt.Load()))
	}
	prev := pic.YUV()
	until := time.Now().Add(3 * time.Second)
	for prev == pic.YUV() && time.Now().Before(until) {
		time.Sleep(10 * time.Millisecond)
	}
	if prev == pic.YUV() || b.heard.Load()-before < 10 {
		t.Fatal("screen or speech stopped")
	}
	a.waitAudio(t)
	b.waitAudio(t)
}

func TestFECRecoverablePairKeepsScreenQuality(t *testing.T) {
	r, p := repairRoom()
	now := time.Now()
	for i := range 10 {
		at := now.Add(time.Duration(i) * 500 * time.Millisecond)
		p.net.packets, p.net.lost, p.net.burst = 2, 2, 2
		r.consumeReport(p, p.net.report(at), at)
		if p.voice.tx.depth < 2 || r.control.remote || r.vq.protectedUntil.Load() != 0 {
			t.Fatal("two pre-FEC losses unnecessarily throttled video")
		}
	}
}

func TestFastFeedbackSevereBacklog(t *testing.T) {
	r, _ := repairRoom()
	r.sources[screen] = nil
	r.sources[camera] = &publisher{kind: camera, adjust: make(chan vcodec.Options, 1)}
	now := time.Now()
	for i := range 2 {
		r.vq.pressure.Add(3)
		r.checkPaths(now.Add(time.Duration(i) * reportPeriod))
	}
	o := r.sources[camera].opts
	if r.control.level != 2 || o.Width != 640 || o.Height != 360 || o.FPS != 24 {
		t.Fatal("camera must adapt to severe backlog", r.control.level, o)
	}
}

func TestSlowFeedbackStillAdapts(t *testing.T) {
	var c congestion
	now := time.Now()
	for i := range 7 {
		c.sample(now.Add(time.Duration(i)*reportPeriod), i == 0 || i == 6)
	}
	if c.level != 1 {
		t.Fatal("legacy feedback was forgotten between samples")
	}
}

func TestVideoRepairIdleSurfaceFallback(t *testing.T) {
	r, p := repairRoom()
	pic := newDecoder(t.Context())
	defer pic.stop()
	p.video[screen].Store(pic)
	for range cap(pic.input) {
		pic.input <- []byte{3}
	}
	pic.parkDecoder()
	if len(pic.input) != 1 || <-pic.input != nil {
		t.Fatal("stale work after handoff")
	}
	pic.refresh.Store(true)
	now := time.Now()
	r.requestVideoRepair(p, now)
	dequeueVideo(t, r, requestIDR)
	r.requestVideoRepair(p, now.Add(time.Second))
	if len(r.media) != 0 {
		t.Fatal("repeated idle request")
	}
}

// Model a busy stream with 180 ms extra delay, while datagrams (including
// telemetry) arrive immediately. A small dependent frame or idle probe
// must not start a 28 ms expiry timer for a reference still in flight.
func TestScreenOrderUnderStreamDelay(t *testing.T) {
	r, p := repairRoom()
	viewer, rx := repairRoom()
	r.repairs = make(chan queuedMedia, 2)
	r.vq.pending = make(chan videoMessage, 2)
	p.screenID.Store(123)
	write := r.packetWriter(t.Context(), "B", new(atomic.Uint32), true, p)
	var stream [][]byte
	for _, small := range []bool{false, true} {
		packet := sampleSpeech(1)
		packet[1] = 128 | videoPT
		if !small {
			packet = append(packet, make([]byte, 1150)...)
		}
		r.video[screen].fast.Store(small)
		write(packet)
		if len(r.vq.pending) != 1 {
			t.Fatal("no video queued")
		}
		m := <-r.vq.pending
		if m.kind != screen {
			t.Fatal("wrong track")
		}
		err := r.vq.transmit(m, func(msg message) error {
			if len(msg.Packet) < reliableMinimum || msg.Packet[15] != streamShard {
				t.Fatal("screen delta could overtake its reference")
			}
			r.requestVideoRepair(p, time.Now().Add(70*time.Millisecond))
			if len(r.media)+len(r.repairs) != 0 {
				t.Fatal("probed an unfinished write")
			}
			stream = append(stream, bytes.Clone(msg.Packet))
			return nil
		})
		m.recycle()
		if err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	r.requestVideoRepair(p, now.Add(60*time.Millisecond))
	if len(r.media) != 0 || len(r.repairs) != 1 {
		t.Fatal("idle probe overtook ordered video")
	}
	probe := (<-r.repairs).Packet
	if len(probe) != reliableMinimum || probe[5] != announceTail {
		t.Fatal("invalid ordered probe")
	}
	delivered := 0
	later := now.Add(180 * time.Millisecond)
	for _, b := range stream {
		rx.net.receiveVideo(b, later, func([]byte) { delivered++ })
	}
	viewer.receiveVideoRequest(rx, probe, later.Add(60*time.Millisecond))
	if delivered != 2 || rx.net.missing != 0 || !rx.net.rx[screen].gap.IsZero() {
		t.Fatal("intact stream expired")
	}
	// A dropped final record at the relay must still trigger recovery.
	missing, peer := repairRoom()
	missing.receiveVideoRequest(peer, probe, later)
	missing.requestVideoRepair(peer, later.Add(10*time.Millisecond))
	dequeueVideo(t, missing, requestBundle)
}
