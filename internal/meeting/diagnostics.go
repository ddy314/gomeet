package meeting

import (
	"encoding/binary"
	"sync/atomic"
	"time"
)

// LinkStats is scoped to a single viewer. FrameRTT is measured from
// packetization to acknowledgement of a complete H.264 frame. It includes
// the return path, but excludes the viewer's wait for the next report.
type LinkStats struct {
	RelayMS, PeerRelayMS, FrameRTT int
	ReceiveFPS, GapMS              int
	SendFPS, SendKbps, BlockMS     int
	Remote                         bool
}

const (
	statsTag    = "\xf9GS1"
	statsLength = 26
	statsTTL    = 4 * time.Second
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
	enabled    bool
	next, last time.Time
	stats      LinkStats
	source     *publisher
	picture    *Picture
}

func (r *room) sampleLinks(now time.Time) {
	src := r.sources[screen]
	for _, p := range r.peers {
		m := &p.diagnostics
		pic := p.video[screen].Load()
		if src != m.source || pic != m.picture {
			*m = linkMeter{enabled: m.enabled, source: src, picture: pic}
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
		st.RelayMS = r.conn.RelayRTT()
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
			st.SendFPS, st.SendKbps, st.BlockMS = src.stats.FPS, src.stats.Kbps, src.stats.BlockMS
		}
		if !m.enabled {
			continue
		}
		b := make([]byte, statsLength)
		copy(b, statsTag)
		for i, n := range []int{st.RelayMS, fps, gap, st.SendFPS, st.SendKbps, st.BlockMS, st.FrameRTT} {
			binary.BigEndian.PutUint16(b[4+2*i:], uint16(min(65535, n)))
		}
		if marker != 0 && ageMS(marker, now) < 3000 {
			binary.BigEndian.PutUint32(b[18:], uint32(marker>>32))
			binary.BigEndian.PutUint32(b[22:], ageMS(marker, now))
		}
		r.repairMedia(p, b, 0)
	}
}

func (r *room) receiveStats(p *peer, b []byte, now time.Time) {
	m := &p.diagnostics
	if !m.enabled || len(b) != statsLength || now.Sub(m.last) < 250*time.Millisecond {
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
		if id != 0 && hold < 3000 {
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
	}
}
