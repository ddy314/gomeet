package meeting

import (
	"bytes"
	"encoding/binary"
	"math"
	"slices"
	"testing"
	"time"

	"golang.org/x/time/rate"
)

func TestAdaptiveVoiceBurstAndFeedback(t *testing.T) {
	var p peer
	var room room
	var rx incomingVoice
	start := time.Now()
	var heard []uint16
	deliver := func(b []byte) { heard = append(heard, sequence(b)) }
	for i := range 12 {
		now := start.Add(time.Duration(i) * frameTime)
		raw := sampleSpeech(i)
		b := p.voice.tx.encode(raw, 1, now, true)
		clear(raw)
		if i == 2 || i == 3 || i == 6 || i == 7 {
			continue
		}
		p.net.observeSpeech(b, now)
		if i == 4 {
			report := p.net.report(now)
			if len(report) != feedbackSize || report[9] != 2 || report[10] != 2 || p.net.cushion.Load() != 50 {
				t.Fatal("burst missed", report)
			}
			room.consumeReport(&p, report, now)
			if p.voice.tx.depth != 2 {
				t.Fatal("did not adapt FEC")
			}
			// Begin testing recovery once feedback has reached the sender.
		}
		if i >= 5 {
			rx.receive(b, now, deliver)
		}
	}
	if !slices.Contains(heard, uint16(0)) || !slices.Contains(heard, uint16(1)) || !rx.gap.IsZero() {
		t.Fatal("failed to recover across wrap", heard)
	}
	// A new mic must not inherit ciphertext from a previous speaker.
	b := p.voice.tx.encode(sampleSpeech(12), 2, start.Add(12*frameTime), true)
	if len(b) != voiceHeader+2+len(sampleSpeech(12)) {
		t.Fatal("previous epoch leaked")
	}
	for i := 13; i <= 300; i++ {
		now := start.Add(time.Duration(i) * frameTime)
		b = p.voice.tx.encode(sampleSpeech(i), 2, now, true)
		p.net.observeSpeech(b, now)
	}
	if len(b) != voiceHeader+2*(2+len(sampleSpeech(0))) || p.net.cushion.Load() != 18 {
		t.Fatal("failed to release protection")
	}
}

func TestVideoShards(t *testing.T) {
	now := time.Now()
	for _, size := range []int{18, 720, 721, 1440, 1441, 2010, 4080} {
		want := bytes.Repeat([]byte{0xed}, size)
		copy(want, bundleHeader)
		for i := 4; i < size; i++ {
			want[i] = byte(i * 17)
		}
		slab := new(videoSlab)
		copy(slab[videoHeader:], want)
		var tx mediaPath
		q := videoQueue{pace: rate.NewLimiter(250, 18)}
		m := videoMessage{path: &tx, kind: screen, fast: true, created: now, peer: t.Context(), message: message{Packet: slab[:videoHeader+size]}}
		var packets [][]byte
		err := q.transmit(m, func(b message) error { packets = append(packets, bytes.Clone(b.Packet)); return nil })
		if err != nil {
			t.Fatal(err)
		}
		count := (size + shardBytes - 1) / shardBytes
		if count > 1 && count <= 3 && len(packets) != count+1 {
			t.Fatal("missing parity")
		}
		for drop := -1; drop < len(packets); drop++ {
			var rx mediaPath
			got := 0
			for i := len(packets) - 1; i >= 0; i-- {
				if i == drop {
					continue
				}
				b := packets[i]
				if count <= 3 && len(b) > 740 || count > 3 && len(b) < reliableMinimum {
					t.Fatal("wrong transport", len(b))
				}
				for range 2 {
					rx.receiveVideo(b, now, func(v []byte) {
						if !bytes.Equal(v, want) {
							t.Fatalf("corrupt frame size=%d missing=%d", size, drop)
						}
						got++
					})
				}
			}
			if got != 1 && !(len(packets) == 1 && drop == 0 && got == 0) {
				t.Fatal("incorrect delivery count", size, drop, got)
			}
		}
	}
}

func TestDatagramOrderingAndDeadline(t *testing.T) {
	var rx mediaPath
	start := time.Now()
	var order []byte
	deliver := func(b []byte) { order = append(order, b[4]) }
	receive := func(id uint32, ms int, reliable bool) {
		b := make([]byte, videoHeader+18)
		copy(b, videoData)
		binary.BigEndian.PutUint32(b[4:], id)
		binary.BigEndian.PutUint16(b[12:], 18)
		copy(b[videoHeader:], bundleHeader)
		b[videoHeader+4] = byte(id)
		if reliable {
			b[15] = streamShard
			b = append(b, make([]byte, reliableMinimum-len(b))...)
		}
		rx.receiveVideo(b, start.Add(time.Duration(ms)*time.Millisecond), deliver)
	}
	receive(1, 1, false)
	receive(0, 9, true)
	receive(3, 10, false)
	receive(5, 31, true)
	rx.rx[camera].drain(start.Add(40*time.Millisecond), &rx, deliver)
	if !bytes.Equal(order, []byte{0, 1, 3}) || rx.missing != 1 {
		t.Fatal(order, rx.missing)
	}
	receive(4, 42, false)
	receive(2, 43, false)
	if !bytes.Equal(order, []byte{0, 1, 3, 4, 5}) {
		t.Fatal(order)
	}
}

func TestCongestionHysteresis(t *testing.T) {
	var c congestion
	now := time.Now()
	if c.sample(now, true) || !c.sample(now.Add(reportPeriod), true) || c.level != 1 {
		t.Fatal("pressure detection")
	}
	if c.sample(now.Add(3*time.Second), true) || c.sample(now.Add(9*time.Second), false) || !c.sample(now.Add(19*time.Second), false) || c.level != 0 {
		t.Fatal("unstable recovery")
	}
	for _, kind := range []int{screen, camera} {
		for n := 1; n < MaxMembers; n++ {
			base := options(kind, FullHD, n, false)
			prior := base
			for level := 1; level <= 3; level++ {
				v := adapt(base, level)
				if v.Width > prior.Width || v.Height > prior.Height || v.FPS > prior.FPS || v.Bitrate > prior.Bitrate {
					t.Fatalf("non-monotonic limit %v -> %v", prior, v)
				}
				if kind == screen && n == 1 && level < 3 && v.FPS != 60 {
					t.Fatal("reduced fps before resolution")
				}
				prior = v
			}
		}
	}
}

func TestClockCorrection(t *testing.T) {
	now := time.Now()
	s := speaker{newest: 1, playedSeq: 65535, newestAt: now, deadline: now}
	s.followClock(now, 30*time.Millisecond)
	if s.correction >= 0 || !s.deadline.Before(now) {
		t.Fatal("didn't drain surplus across wrap")
	}
	var src [frameSize]float32
	for i := range src {
		src[i] = float32(i)
	}
	var dst [frameSize + maxCorrection]float32
	for d := -maxCorrection; d <= maxCorrection; d++ {
		f := fitPCM(src[:], d, &dst)
		if len(f) != frameSize+d || f[0] != 0 || f[len(f)-1] != frameSize-1 || !slices.IsSorted(f) {
			t.Fatal("discontinuity", d)
		}
	}
}

func TestCompactVoice(t *testing.T) {
	var pcm [frameSize]float32
	for i := range pcm {
		pcm[i] = float32(math.Sin(2 * math.Pi * float64(i%240) / 240))
	}
	orig := pcm
	skip := compactVoice(pcm[:])
	if skip != 240 || !slices.Equal(orig[:frameSize-skip], pcm[:frameSize-skip]) {
		t.Fatal("changed the pitch of a steady voice", skip)
	}
	clear(pcm[:])
	pcm[222] = 1
	if compactVoice(pcm[:]) != 0 {
		t.Fatal("removed a transient")
	}
}
