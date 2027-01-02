package meeting

import (
	"encoding/binary"
	"sync/atomic"
	"time"

	"github.com/ddy314/gomeet/internal/relay"
	"github.com/ddy314/gomeet/internal/vcodec"
)

// LinkStats is scoped to a single viewer. FrameRTT is measured from
// packetization to acknowledgement of a complete H.264 frame. It includes
// the return path, but excludes the viewer's wait for the next report.
type LinkStats struct {
	RelayMS, PeerRelayMS, FrameRTT int
	ReceiveFPS, GapMS              int
	SendFPS, SendKbps, BlockMS     int
	Remote                         bool
	// Transport and capture counters always stay local.
	Protocol                              string
	WindowBytes, SentPackets, LostPackets uint64
	HasInterval                           bool
	Capture                               vcodec.CaptureRates
	TargetFPS, Level, PaceMS, WriteMS     int
	Late, Expired, Refresh                int
}

const (
	statsTag           = "\xf9GS1"
	statsLength        = 26
	statsDetailsLength = statsLength + 7*2
	statsTTL           = 4 * time.Second
)

type screenMeter struct {
	frames, last, peak atomic.Int64
	marker             atomic.Uint64
}

func (m *screenMeter) decoded() {
	now := time.Since(videoEpoch).Milliseconds()
	if prev := m.last.Swap(now); prev > 0 && now > prev {
		for old := m.peak.Load(); now-prev > old && !m.peak.CompareAndSwap(old, now-prev); old = m.peak.Load() {
		}
	}
	m.frames.Add(1)
}

// The RTP timestamp survives each peer's sequence-number offset. Keep a small bounded
// history on the sending track. The low 32 bits are monotonic milliseconds.
// Neither side sends its wall clock or relies on synchronized clocks.
func mark(stamp uint32, now time.Time) uint64 {
	return uint64(stamp)<<32 | uint64(uint32(now.Sub(videoEpoch).Milliseconds()))
}

func ageMS(mark uint64, now time.Time) uint32 {
	return uint32(now.Sub(videoEpoch).Milliseconds()) - uint32(mark)
}

type linkMeter struct {
	enabled, details       bool
	lastAck                uint32
	late, expired, refresh int
	next, last             time.Time
	stats                  LinkStats
	previous               relay.PathStats
	source                 *publisher
	picture                *Picture
}

// QUIC can retract losses after late acknowledgements. Keep the raw
// baseline, and never report an unsigned wrap or a lifetime first sample.
func (m *linkMeter) samplePath(path relay.PathStats) {
	prev := m.previous
	m.previous = path
	s := &m.stats
	s.Protocol, s.RelayMS, s.WindowBytes = path.Protocol, path.RTTMillis, path.Window
	s.HasInterval = path.Protocol == "QUIC" && prev.Protocol == path.Protocol && path.Sent >= prev.Sent
	s.SentPackets, s.LostPackets = 0, 0
	if s.HasInterval {
		s.SentPackets = path.Sent - prev.Sent
		s.LostPackets = path.Lost - min(path.Lost, prev.Lost)
	}
}

func (m *linkMeter) reportSize() int {
	if m.details {
		return statsDetailsLength
	}
	return statsLength
}

func (r *room) sampleLinks(now time.Time) {
	src := r.sources[screen]
	for _, p := range r.peers {
		m := &p.diagnostics
		pic := p.video[screen].Load()
		if src != m.source || pic != m.picture {
			if src != m.source {
				p.net.screenPace.Store(0)
				p.net.screenWrite.Store(0)
			}
			*m = linkMeter{enabled: m.enabled, details: m.details, source: src, picture: pic}
		}
		if (src == nil && pic == nil) || now.Before(m.next) {
			continue
		}
		elapsed := time.Second
		if !m.next.IsZero() {
			elapsed += now.Sub(m.next)
		}
		m.next = now.Add(time.Second)
		st := &m.stats
		if now.Sub(m.last) > statsTTL {
			*st = LinkStats{}
		}
		m.samplePath(r.conn.PathStats())
		var marker uint64
		var fps, gap int
		if pic != nil {
			fps = int(float64(pic.meter.frames.Swap(0))/elapsed.Seconds() + 0.5)
			gap = int(pic.meter.peak.Swap(0))
			if last := pic.meter.last.Load(); last > 0 {
				gap = max(gap, int(now.Sub(videoEpoch).Milliseconds()-last))
			}
			// When both peers share, each UI focuses on its own outgoing
			// stream. Always report local decode metrics to the other side.
			if src == nil {
				st.ReceiveFPS, st.GapMS = fps, gap
			}
			marker = pic.meter.marker.Load()
		}
		if src != nil {
			sample := src.screenStats(now)
			st.SendFPS, st.SendKbps, st.BlockMS = sample.FPS, sample.Kbps, sample.BlockMS
			st.Capture = sample.Capture
			// Level is retained on the wire for older viewers. Camera
			// adaptation must never be reported as a screen downgrade.
			st.TargetFPS, st.Level = src.opts.FPS, 0
			st.PaceMS = int(time.Duration(p.net.screenPace.Swap(0)).Milliseconds())
			st.WriteMS = int(time.Duration(p.net.screenWrite.Swap(0)).Milliseconds())
			st.Late, st.Expired, st.Refresh = m.late, m.expired, m.refresh
			m.late, m.expired, m.refresh = 0, 0, 0
		}
		if !m.enabled {
			continue
		}
		b := make([]byte, m.reportSize())
		copy(b, statsTag)
		for i, n := range []int{st.RelayMS, fps, gap, st.SendFPS, st.SendKbps, st.BlockMS, st.FrameRTT} {
			binary.BigEndian.PutUint16(b[4+2*i:], uint16(min(65535, n)))
		}
		if marker != 0 && ageMS(marker, now) < 3000 {
			binary.BigEndian.PutUint32(b[18:], uint32(marker>>32))
			binary.BigEndian.PutUint32(b[22:], ageMS(marker, now))
		}
		// A viewer never echoes the presenter's measurements back.
		if m.details && src != nil {
			for i, n := range [...]int{st.TargetFPS, st.Level, st.PaceMS, st.WriteMS, st.Late, st.Expired, st.Refresh} {
				binary.BigEndian.PutUint16(b[statsLength+2*i:], uint16(min(65535, n)))
			}
		}
		r.repairMedia(p, b, 0)
	}
}

func (r *room) receiveStats(p *peer, b []byte, now time.Time) {
	m := &p.diagnostics
	if !m.enabled || len(b) != m.reportSize() || now.Sub(m.last) < 250*time.Millisecond {
		return
	}
	if m.source == nil && m.picture == nil {
		return
	}
	m.last = now
	st := &m.stats
	st.Remote = true
	read := func(i int) int { return int(binary.BigEndian.Uint16(b[4+2*i:])) }
	st.PeerRelayMS = read(0)
	if m.source != nil {
		st.ReceiveFPS, st.GapMS = read(1), read(2)
		st.FrameRTT = 0
		id, hold := binary.BigEndian.Uint32(b[18:]), binary.BigEndian.Uint32(b[22:])
		// A quiet or stalled viewer may report the same marker several
		// times. Only a new frame gives a new timing sample.
		if id != 0 && id != m.lastAck && hold < 3000 {
			m.lastAck = id
			sent := &r.video[screen].sent
			for i := range sent {
				v := sent[i].Load()
				if uint32(v>>32) == id {
					if age := ageMS(v, now); age >= hold && age < 10000 {
						st.FrameRTT = int(age - hold)
					}
					break
				}
			}
		}
	}
	if m.picture != nil && m.source == nil {
		st.SendFPS, st.SendKbps, st.BlockMS, st.FrameRTT = read(3), read(4), read(5), read(6)
		if m.details {
			detail := func(i int) int { return int(binary.BigEndian.Uint16(b[statsLength+2*i:])) }
			st.TargetFPS, st.Level, st.PaceMS, st.WriteMS = detail(0), detail(1), detail(2), detail(3)
			st.Late, st.Expired, st.Refresh = detail(4), detail(5), detail(6)
		}
	}
}
