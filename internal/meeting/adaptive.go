package meeting

import (
	"encoding/binary"
	"sync/atomic"
	"time"

	"github.com/ddy314/gomeet/internal/vcodec"
)

const (
	pathFeedback = "\xf9GF3"
	reportPeriod = 80 * time.Millisecond
)

// Only the room loop mutates receive statistics. The decoder reads the
// cushion independently, and the packet writer sees negotiated capability.
type mediaPath struct {
	repair atomic.Bool

	screenPace, screenWrite atomic.Int64 // nanoseconds since previous diagnostic sample

	cache                [2]videoHistory
	reportInterval       time.Duration
	enabled              atomic.Bool
	cushion              atomic.Int32
	rx                   [2]videoWindow
	tx                   [2]uint32 // single video sender
	epoch                uint64
	lastSeq              uint16
	lastVoice            time.Time
	jitter               time.Duration
	holdUntil            time.Time
	packets, lost, burst int
	video, missing, late int
	origin               time.Time
	base, recent         int32
	baseSince            time.Time
	nextReport           time.Time
	serial, ack          uint32
	lastFeedback         time.Time
	previousLoss         bool
}

// Look at the newest SRTP sequence, never at retries or redundant copies.
// Estimate interarrival variation relative to 20ms * sequence distance.
func (l *mediaPath) observeSpeech(data []byte, now time.Time) {
	if len(data) < voiceHeader+14 {
		return
	}
	epoch := binary.BigEndian.Uint64(data[4:])
	if epoch == 0 || epoch < l.epoch {
		return
	}
	var seq uint16
	for tail := data[voiceHeader:]; ; {
		if len(tail) < 2 {
			return
		}
		n := int(binary.BigEndian.Uint16(tail))
		tail = tail[2:]
		if n > len(tail) || !audioRTP(tail[:n]) {
			return
		}
		seq = sequence(tail)
		tail = tail[n:]
		if len(tail) == 0 {
			break
		}
	}
	if epoch != l.epoch || now.Sub(l.lastVoice) > time.Second {
		l.epoch = epoch
		l.jitter = 0
		l.holdUntil = now.Add(time.Second)
		l.cushion.Store(30)
	} else {
		step := int(int16(seq - l.lastSeq))
		if step <= 0 {
			return
		}
		diff := now.Sub(l.lastVoice) - time.Duration(step)*frameTime
		l.jitter += (min(100*time.Millisecond, diff.Abs()) - l.jitter) / 16
		gap := min(maxGap, step-1)
		l.lost += gap
		l.burst = max(l.burst, gap)
		// A fast attack and slow release, discretized to playout periods.
		var want int32 = 18
		if gap != 0 || l.jitter > 2*time.Millisecond {
			want = 30
		}
		if gap >= 2 || l.jitter > 6*time.Millisecond {
			want = 50
		}
		if gap >= 3 || l.jitter > 13*time.Millisecond {
			want = 70
		}
		current := l.cushion.Load()
		unstable := gap > 0 || l.jitter > 2*time.Millisecond
		if want > current || want == current && unstable || !now.Before(l.holdUntil) {
			l.cushion.Store(want)
			l.holdUntil = now.Add(2 * time.Second)
		}
	}
	l.packets++
	l.lastSeq, l.lastVoice = seq, now
}

// Compare against the minimum of the current and previous 2 s windows.
// A step in propagation delay must not look like a growing queue for 30 s.
func (l *mediaPath) transit(stamp uint32, now time.Time) {
	const window = 2 * time.Second
	if l.origin.IsZero() {
		l.origin = now
	}
	d := int32(uint32(now.Sub(l.origin).Milliseconds()) - stamp)
	if l.baseSince.IsZero() || now.Sub(l.baseSince) >= 2*window {
		l.base, l.recent, l.baseSince = d, d, now
	} else if now.Sub(l.baseSince) >= window {
		l.base, l.recent, l.baseSince = l.recent, d, l.baseSince.Add(window)
	}
	l.recent = min(l.recent, d)
	if d-min(l.base, l.recent) > 70 {
		l.late++
	}
	l.video++
}

// Tag, report sequence, received originals, missing originals, longest
// gap, interarrival jitter (ms), video records, expired records, late records.
const feedbackSize = 15

func (l *mediaPath) report(now time.Time) []byte {
	if now.Before(l.nextReport) || l.packets+l.video+l.missing == 0 {
		return nil
	}
	l.nextReport = now.Add(max(reportPeriod, l.reportInterval))
	l.serial++
	b := binary.BigEndian.AppendUint32([]byte(pathFeedback), l.serial)
	for _, n := range []int{l.packets, l.lost, l.burst, int(l.jitter.Milliseconds()), l.video, l.missing, l.late} {
		b = append(b, byte(min(n, 255)))
	}
	l.packets, l.lost, l.burst, l.video, l.missing, l.late = 0, 0, 0, 0, 0, 0
	return b
}

func (r *room) consumeReport(p *peer, b []byte, now time.Time) {
	if len(b) != feedbackSize {
		return
	}
	l := &p.net
	seq := binary.BigEndian.Uint32(b[4:])
	if int32(seq-l.ack) <= 0 || now.Sub(l.lastFeedback) < reportPeriod/2 {
		return
	}
	received, lost, burst, jitter := int(b[8]), int(b[9]), int(b[10]), int(b[11])
	video, missing, late := int(b[12]), int(b[13]), int(b[14])
	p.diagnostics.late += late
	p.diagnostics.expired += missing
	repeatedLoss := missing != 0 && l.previousLoss && now.Sub(l.lastFeedback) <= pressureInterval
	l.ack, l.lastFeedback, l.previousLoss = seq, now, missing != 0
	if burst >= 2 || lost >= 2 || jitter >= 12 {
		p.voice.tx.protect(max(2, burst), now)
	}
	// These counters measure missing originals *before* FEC. Repeated
	// pairs can be fully recovered without sacrificing screen quality.
	// Larger bursts, queueing and actual audio retries protect speech.
	voicePressure := burst >= 3 || lost >= 3 || received >= 2 && jitter >= 16
	if voicePressure || missing >= 2 {
		r.vq.protect(now)
	}
	// A delay shift or sparse video expiry alone can justify trimming the
	// rate once, but never a cascade to the lowest frame rate. Old peers
	// may report every packet as late for up to 30 seconds after a shift.
	if voicePressure || missing >= 2 || repeatedLoss {
		r.control.remote = true
	} else if late >= 2 && late*4 >= video || missing == 1 {
		r.control.caution = true
	}
}

const (
	pressureInterval = 600 * time.Millisecond // includes legacy 480 ms reports
	recoveryInterval = 6 * time.Second
)

type congestion struct {
	level                  int
	remote, caution        bool
	lastHard, lastSoft     time.Time
	next, changed, lastBad time.Time
	probing                bool
	recovery               time.Duration
	writeLoad              float64
}

// Count pairs, not empty ticks between reports. Isolated loss must not
// restart the recovery timer. Keep weak and strong evidence separate.
func (c *congestion) sample(now time.Time, pressured bool) bool {
	hard := pressured && now.Sub(c.lastHard) <= pressureInterval
	soft := c.caution && now.Sub(c.lastSoft) <= pressureInterval
	if pressured {
		c.lastHard = now
	}
	if c.caution {
		c.lastSoft = now
	}
	if hard || soft && c.level <= 1 {
		c.lastBad = now
	}
	old := c.level
	if (hard || soft && c.level == 0) && now.Sub(c.changed) >= 800*time.Millisecond {
		c.level = min(3, c.level+1)
		// Back off after a failed probe on a genuinely limited uplink.
		if c.probing && now.Sub(c.changed) <= 3*time.Second {
			c.recovery = min(4*recoveryInterval, 2*max(recoveryInterval, c.recovery))
		}
		c.probing = false
	} else if !pressured && c.level > 0 && now.Sub(c.lastBad) >= max(recoveryInterval, c.recovery) && now.Sub(c.changed) >= recoveryInterval {
		c.level--
		c.probing = true
	} else if c.probing && now.Sub(c.changed) > 3*time.Second {
		c.probing, c.recovery = false, 0
	}
	if old == c.level {
		return false
	}
	c.changed = now
	c.lastHard, c.lastSoft = time.Time{}, time.Time{}
	return true
}

func (r *room) checkPaths(now time.Time) {
	for _, p := range r.peers {
		if p.net.repair.Load() {
			r.requestVideoRepair(p, now)
		}
		if !p.net.enabled.Load() {
			continue
		}
		p.net.reportInterval = time.Duration(len(r.peers)) * 40 * time.Millisecond
		if !p.net.repair.Load() {
			// Avoid changing feedback semantics for legacy senders.
			p.net.reportInterval = 480 * time.Millisecond
		}
		for i := range p.net.rx {
			p.net.rx[i].drain(now, &p.net, p.link.deliver)
		}
		if b := p.net.report(now); b != nil {
			r.repairMedia(p, b, 0)
		}
	}
	c := &r.control
	if now.Before(c.next) {
		return
	}
	interval := reportPeriod
	if !c.next.IsZero() {
		interval += now.Sub(c.next)
	}
	c.next = now.Add(reportPeriod)
	blocked := r.vq.pressure.Swap(0)
	busy := time.Duration(r.vq.writeTime.Swap(0))
	if r.sources[camera] == nil && r.sources[screen] == nil {
		*c = congestion{next: c.next}
		return
	}
	// With a tight queue, blocking writes can stall the encoder long
	// before any individual record reaches 85 ms. Require queued work
	// as well as high utilization before forcing a reduction. Leave
	// headroom for the next tier before trying to increase the rate.
	load := min(1, float64(busy)/float64(interval))
	c.writeLoad += (load - c.writeLoad) / 8
	if c.level > 0 && c.writeLoad >= 0.5 {
		c.lastBad = now
	}
	saturated := blocked >= 3 || load >= 0.8 && len(r.vq.pending) > 1
	if c.sample(now, c.remote || saturated) {
		if c.level == 1 && saturated {
			c.level = 2
		}
		r.rebalance()
	}
	c.remote, c.caution = false, false
}

// Reserve at least the nominal average bits per frame. Reducing bitrate
// alone at fixed dimensions can smear text just as much as downscaling.
func limitScreen(o vcodec.Options, budget int) vcodec.Options {
	if budget < o.Bitrate {
		budget = max(budget, (o.Bitrate+o.FPS-1)/o.FPS)
		o.FPS = o.FPS * budget / o.Bitrate
		o.Bitrate = budget
	}
	return o
}

// Congestion and room size share the same screen policy. Only the camera
// may change dimensions while live.
func adapt(o vcodec.Options, level int) vcodec.Options {
	if level == 0 {
		return o
	}
	budget := o.Bitrate * (100 - 18*level) / 100
	if o.Camera {
		o.Width, o.Height = min(o.Width, 640), min(o.Height, 360)
		o.FPS = min(o.FPS, 24)
		o.Bitrate = min(budget, 600000/level)
		return o
	}
	rate := [...]int{0, 2700000, 1500000, 720000}[level]
	if o.Height == 1440 {
		rate = [...]int{0, 4000000, 2000000, 720000}[level]
	}
	o = limitScreen(o, min(budget, rate))
	if o.Height == 1440 {
		o.FPS = min(o.FPS, [...]int{0, 30, 15, 6}[level])
	}
	return o
}

// A keyframe must encode the whole desktop even when only the cursor
// moved. Give the codec room for one detailed refresh without raising the
// transport budget. The bounded writer stalls the encoder, so capture can
// discard stale input frames. Bound the excess for large meetings.
func encoderOptions(o vcodec.Options) vcodec.Options {
	if !o.Camera {
		ideal := 720000
		switch o.Height {
		case 1080:
			ideal = 1200000
		case 1440:
			ideal = 2000000
		}
		o.Bitrate = max(o.Bitrate, min(ideal, 3*o.Bitrate))
	}
	return o
}
