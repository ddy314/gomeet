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
	repair               atomic.Bool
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
	base                 int32
	baseSince            time.Time
	nextReport           time.Time
	serial, ack          uint32
	lastFeedback         time.Time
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

// Relative transit delay requires no wall-clock synchronization. Use a
// periodically renewed minimum to bound clock drift on long meetings.
func (l *mediaPath) transit(stamp uint32, now time.Time) {
	if l.origin.IsZero() {
		l.origin = now
	}
	d := int32(uint32(now.Sub(l.origin).Milliseconds()) - stamp)
	if l.baseSince.IsZero() || d < l.base || now.Sub(l.baseSince) > 30*time.Second {
		l.base, l.baseSince = d, now
	}
	if d-l.base > 70 {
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
	l.ack, l.lastFeedback = seq, now
	received, lost, burst, jitter := int(b[8]), int(b[9]), int(b[10]), int(b[11])
	video, missing, late := int(b[12]), int(b[13]), int(b[14])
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
	// Do not restart an encoder for a single isolated loss. Require
	// persistent queueing, video loss or substantial microphone trouble.
	if late >= 2 && late*4 >= video || missing >= 1 || voicePressure {
		r.control.remote = true
	}
}

type congestion struct {
	level, stress          int
	remote                 bool
	next, changed, lastBad time.Time
}

// Reduce sharply on sustained pressure. A stable interval is required for
// each recovery step since changing the active encoder costs a keyframe.
func (c *congestion) sample(now time.Time, pressured bool) bool {
	// Mixed-version feedback intervals range from 80 to 480 ms. A tick
	// without a report is not evidence of recovery on slower paths.
	if now.Sub(c.lastBad) > 600*time.Millisecond {
		c.stress = 0
	}
	if pressured {
		c.stress++
		c.lastBad = now
	}
	old := c.level
	if pressured && c.stress >= 2 && now.Sub(c.changed) >= 800*time.Millisecond {
		c.level = min(3, c.level+1)
	} else if !pressured && c.level > 0 && now.Sub(c.lastBad) >= 15*time.Second && now.Sub(c.changed) >= 15*time.Second {
		c.level--
	}
	if old == c.level {
		return false
	}
	c.changed = now
	c.stress = 0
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
	c.next = now.Add(reportPeriod)
	blocked := r.vq.pressure.Swap(0)
	if r.sources[camera] == nil && r.sources[screen] == nil {
		*c = congestion{next: c.next}
		return
	}
	// Many bundles queued over 85 ms in one interval indicate serious
	// saturation. Skip a costly intermediate encoder/decoder restart.
	if c.sample(now, c.remote || blocked >= 3) {
		if c.level == 1 && blocked >= 3 {
			c.level = 2
		}
		r.rebalance()
	}
	c.remote = false
}

// Prefer fewer pixels to fewer refreshes. All ceilings are applied after
// the user's quality choice and the room's fan-out limit.
func adapt(o vcodec.Options, level int) vcodec.Options {
	if level == 0 {
		return o
	}
	tier := []struct{ w, h, fps, rate int }{{}, {1600, 900, 60, 2700000}, {1280, 720, 60, 1500000}, {960, 540, 30, 720000}}[level]
	if o.Camera {
		tier.w, tier.h, tier.fps, tier.rate = 640, 360, 24, 600000/level
	}
	o.Width = min(o.Width, tier.w)
	o.Height = min(o.Height, tier.h)
	o.FPS = min(o.FPS, tier.fps)
	o.Bitrate = min(o.Bitrate, tier.rate, o.Bitrate*(100-18*level)/100)
	return o
}
