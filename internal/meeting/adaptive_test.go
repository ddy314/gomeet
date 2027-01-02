package meeting

import (
	"bytes"
	"encoding/binary"
	"image"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/ddy314/gomeet/internal/vcodec"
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
	if c.sample(now.Add(3*time.Second), true) || c.sample(now.Add(6*time.Second), false) || !c.sample(now.Add(6*time.Second+reportPeriod), false) || c.level != 0 {
		t.Fatal("one outlier must neither force a drop nor postpone recovery")
	}
	for n := 1; n < MaxMembers; n++ {
		base := options(camera, FullHD, n, false)
		prior := base
		for level := 1; level <= 3; level++ {
			v := adaptCamera(base, level)
			if v.Width > prior.Width || v.Height > prior.Height || v.FPS > prior.FPS || v.Bitrate > prior.Bitrate {
				t.Fatalf("non-monotonic camera limit %v -> %v", prior, v)
			}
			prior = v
		}
	}
}

func TestDetailDelayStep(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		r, p := repairRoom()
		src := &publisher{kind: screen, quality: HighDetail, adjust: make(chan vcodec.Options, 1)}
		r.sources[screen] = src
		r.rebalance()
		start := time.Now()
		<-src.adjust
		for i := range 210 {
			elapsed := time.Duration(i) * reportPeriod
			now := start.Add(elapsed)
			// Transit time increases once and then remains flat. An older
			// receiver reports sustained lateness until its baseline expires.
			offset := time.Duration(0)
			if elapsed >= 2*time.Second && elapsed < 12*time.Second {
				offset = 85 * time.Millisecond
			}
			for j := range 12 {
				at := elapsed + time.Duration(j)*time.Millisecond
				p.net.transit(uint32((at + time.Second - offset).Milliseconds()), start.Add(at))
			}
			if legacy && offset != 0 {
				p.net.late = p.net.video
			}
			r.consumeReport(p, p.net.report(now), now)
			r.checkPaths(now)
			out := src.opts.FitDesktop(image.Pt(3200, 2000))
			if out.Width != 2304 || out.Height != 1440 || out.FPS != 60 || out.Bitrate != 6200000 || len(src.adjust) != 0 {
				t.Fatalf("delay shift collapsed detail after %v (legacy=%v): %+v", elapsed, legacy, out)
			}
		}
	}
}

// Exercise both directions of feedback, including the 16 ms jitter case
// that previously took a two-person 1440p share down to 6 fps in 1.68 s.
func TestScreenIgnoresCongestion(t *testing.T) {
	for _, test := range []string{"jitter", "loss", "expired", "backlog", "combined"} {
		t.Run(test, func(t *testing.T) {
			r, p := repairRoom()
			src := &publisher{kind: screen, quality: HighDetail, adjust: make(chan vcodec.Options, 1)}
			r.sources[screen] = src
			if test == "combined" {
				r.sources[camera] = &publisher{kind: camera, adjust: make(chan vcodec.Options, 1)}
			}
			r.rebalance()
			want := <-src.adjust
			r.vq.pending = make(chan videoMessage, 2)
			start := time.Now()
			for i := range 150 {
				now := start.Add(time.Duration(i) * reportPeriod)
				p.net.packets, p.net.video = 4, 12
				if i < 100 {
					if test == "jitter" || test == "combined" {
						p.net.jitter = 16 * time.Millisecond
					}
					if test == "loss" || test == "combined" {
						p.net.lost, p.net.burst = 3, 3
					}
					if test == "expired" || test == "combined" {
						p.net.missing, p.net.late = 2, 9
					}
					if test == "backlog" || test == "combined" {
						r.vq.pressure.Add(3)
						r.vq.writeTime.Add(int64(reportPeriod))
						if i == 0 {
							r.vq.pending <- videoMessage{}
							r.vq.pending <- videoMessage{}
						}
					}
				} else {
					p.net.jitter = 0
				}
				r.consumeReport(p, p.net.report(now), now)
				r.checkPaths(now)
				if src.opts != want || len(src.adjust) != 0 || r.vq.reduceCamera(now) || r.vq.bytes.Limit() < rate.Limit(6200000*13/80) {
					t.Fatalf("sample %d changed preset or throttled stream: %+v", i, src.opts)
				}
				if i == 99 && test == "combined" && r.control.level != 3 {
					t.Fatal("camera did not respond to sustained pressure")
				}
			}
			if test == "expired" && (p.diagnostics.expired != 200 || p.diagnostics.late != 900) {
				t.Fatal("viewer diagnostics lost")
			}
		})
	}
}

func TestFixedScreenResolution(t *testing.T) {
	for q, want := range map[Quality]vcodec.Options{
		Smooth:     {Width: 1280, Height: 720, FPS: 30, Bitrate: 1800000},
		FullHD:     {Width: 1920, Height: 1080, FPS: 60, Bitrate: 4600000},
		HighDetail: {Width: 2560, Height: 1440, FPS: 60, Bitrate: 6200000},
	} {
		src := &publisher{kind: screen, quality: q, adjust: make(chan vcodec.Options, 1)}
		src.resize(1, false, 0)
		if got := <-src.adjust; got != want {
			t.Fatalf("preset %d: %+v", q, got)
		}
		for _, both := range []bool{false, true} {
			for n := 1; n < MaxMembers; n++ {
				for level := range 4 {
					if rate := src.resize(n, both, level); rate != want.Bitrate || src.opts != want || len(src.adjust) != 0 {
						t.Fatalf("quality=%d viewers=%d camera=%t level=%d: %+v", q, n, both, level, src.opts)
					}
				}
			}
		}
	}
}

func TestFailedQualityProbeBacksOff(t *testing.T) {
	var c congestion
	now := time.Now()
	for i := range 3 {
		c.sample(now, true)
		now = now.Add(reportPeriod)
		if !c.sample(now, true) || c.level != 1 {
			t.Fatal("did not yield to renewed congestion", c)
		}
		wait := recoveryInterval << i
		if c.sample(now.Add(wait-time.Millisecond), false) || !c.sample(now.Add(wait), false) || c.level != 0 {
			t.Fatal("wrong recovery delay", wait, c)
		}
		now = now.Add(wait + time.Second)
	}
	c.sample(now.Add(4*time.Second), false)
	if c.recovery != 0 || c.probing {
		t.Fatal("stable path retained backoff")
	}
}

func TestVideoWriterHeadroom(t *testing.T) {
	r, _ := repairRoom()
	r.sources[screen] = nil
	src := &publisher{kind: camera, adjust: make(chan vcodec.Options, 1)}
	r.sources[camera] = src
	r.rebalance()
	r.vq.pending = make(chan videoMessage, 2)
	now := time.Now()
	run := func(samples int, busy time.Duration) {
		for range samples {
			r.vq.writeTime.Add(int64(busy))
			r.checkPaths(now)
			now = now.Add(reportPeriod)
		}
	}
	run(5, 75*time.Millisecond)
	if r.control.level != 0 {
		t.Fatal("no backlog, should keep full detail")
	}
	// Writes block the encoder even though the queue is too short
	// to accumulate three records older than 85 ms per interval.
	r.vq.pending <- videoMessage{}
	r.vq.pending <- videoMessage{}
	run(2, 75*time.Millisecond)
	if r.control.level != 2 {
		t.Fatal("writer saturation did not cut the rate", r.control)
	}
	<-r.vq.pending
	<-r.vq.pending
	run(150, 52*time.Millisecond)
	if r.control.level != 2 {
		t.Fatal("tried to upgrade on a busy link", r.control)
	}
	run(175, 0)
	if r.control.level != 0 || src.opts != options(camera, FullHD, 1, false) {
		t.Fatal("failed to recover after the writer drained", r.control, src.opts)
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
