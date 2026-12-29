package meeting

import (
	"bytes"
	"context"
	"image"
	"sync/atomic"

	"github.com/ddy314/gomeet/internal/vcodec"
	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"
)

// Picture retains a single immutable image. The UI samples at its own refresh
// rate rather than posting a layout update for every decoded frame.
type Picture struct {
	latest  atomic.Pointer[image.RGBA]
	nv12    atomic.Pointer[vcodec.NV12]
	yuv     atomic.Pointer[image.YCbCr]
	failed  atomic.Bool
	ctx     context.Context
	started bool
	input   chan []byte
	stop    context.CancelFunc
	needKey bool // owned by the sole packet reader
}

// NewPicture wraps an immutable local preview; remote pictures are
// populated by the decoder as soon as a complete keyframe arrives.
func NewPicture(initial *image.RGBA) *Picture {
	p := &Picture{}
	p.latest.Store(initial)
	return p
}

func (p *Picture) NV12() *vcodec.NV12 { return p.nv12.Load() }
func (p *Picture) YUV() *image.YCbCr {
	if f := p.NV12(); f != nil {
		return f.YCbCr()
	}
	return p.yuv.Load()
}
func (p *Picture) Frame() *image.RGBA { return p.latest.Load() }
func (p *Picture) Failed() bool       { return p.failed.Load() }

func newDecoder(parent context.Context) *Picture {
	ctx, cancel := context.WithCancel(parent)
	return &Picture{ctx: ctx, input: make(chan []byte, 5), stop: cancel, needKey: true}
}

func (p *Picture) decode() {
	err := vcodec.DecodeVideo(p.ctx, p.input, p.nv12.Store, func(img *image.YCbCr) {
		p.yuv.Store(img)
		p.nv12.Store(nil)
	}, func(img *image.RGBA) {
		p.latest.Store(img)
		p.yuv.Store(nil)
		p.nv12.Store(nil)
	})
	if err != nil && p.ctx.Err() == nil {
		p.failed.Store(true)
	}
}

func keyUnit(unit []byte) bool {
	// Pion strips AUDs. Require the remaining repeated headers before
	// accepting a recovery frame, including after a lost STAP-A packet.
	const key = 1<<7 | 1<<8 | 1<<5
	var seen uint32
	for {
		i := bytes.Index(unit, []byte{0, 0, 1})
		if i < 0 || i+3 >= len(unit) {
			return false
		}
		unit = unit[i+3:]
		seen |= 1 << (unit[0] & 31)
		if seen&key == key {
			return true
		}
	}
}

func (p *Picture) push(unit []byte) {
	if p.failed.Load() || (p.needKey && !keyUnit(unit)) {
		return
	}
	select {
	case p.input <- unit:
		if !p.started {
			p.started = true
			go p.decode()
		}
		p.needKey = false
	default:
		// A dependent slice cannot be decoded after a discarded reference.
		p.needKey = true
	}
}

// Video rides the ordered part of the relay. Reassemble through the marker,
// rejecting damaged or oversized access units until the next IDR.
type accessUnit struct {
	fragment byte // nonzero while assembling an RFC 6184 FU-A
	data     []byte
	stamp    uint32
	seq      uint16
	received int
	broken   bool
}

// Write FU-A fragments directly into the owned Annex B unit. In
// particular a middle or final fragment cannot start a new IDR after a
// lost RTP packet. Leave single NAL and STAP-A parsing to Pion.
func (a *accessUnit) appendPayload(payload []byte) bool {
	if len(payload) == 0 {
		return false
	}
	if payload[0]&31 != 28 {
		if a.fragment != 0 {
			return false
		}
		var depacketizer codecs.H264Packet
		part, err := depacketizer.Unmarshal(payload)
		if err != nil || len(part) == 0 {
			return false
		}
		a.data = append(a.data, part...)
		return true
	}
	if len(payload) < 2 {
		return false
	}
	start, end := payload[1]&0x80 != 0, payload[1]&0x40 != 0
	kind := payload[1] & 31
	header := payload[0]&0xe0 | kind
	if kind == 0 || kind >= 24 || start && end {
		return false
	}
	if start {
		if a.fragment != 0 {
			return false
		}
		a.fragment = header
		a.data = append(a.data, 0, 0, 0, 1, header)
	} else if a.fragment != header {
		return false
	}
	a.data = append(a.data, payload[2:]...)
	if end {
		a.fragment = 0
	}
	return true
}

func (a *accessUnit) add(packet *rtp.Packet) ([]byte, bool) {
	if a.received != 0 && a.stamp != packet.Timestamp {
		*a = accessUnit{}
	}
	if a.received != 0 && a.seq+1 != packet.SequenceNumber {
		a.broken = true
	}
	a.stamp, a.seq = packet.Timestamp, packet.SequenceNumber
	a.received += len(packet.Payload) + 1
	if a.received > 4<<20 {
		a.broken = true
	}
	if !a.broken && !a.appendPayload(packet.Payload) {
		a.broken = true
	}
	if !packet.Marker {
		return nil, a.broken
	}
	data, bad := a.data, a.broken || a.fragment != 0
	*a = accessUnit{}
	if bad {
		return nil, true
	}
	return data, false
}

func readVideo(t *webrtc.TrackRemote, dest *atomic.Pointer[Picture]) {
	var a accessUnit
	var previous *Picture
	var next uint16
	// Reuse a read buffer. add copies every retained payload before the
	// next Read. The underlying Pion SRTP packet is at most 1492 bytes.
	var buf [1500]byte
	for {
		n, _, err := t.Read(buf[:])
		if err != nil {
			return
		}
		var packet rtp.Packet
		if packet.Unmarshal(buf[:n]) != nil {
			previous = nil
			continue
		}
		pic := dest.Load()
		if pic == nil {
			previous = nil
			continue
		}
		if pic != previous || packet.SequenceNumber != next || a.received != 0 && a.stamp != packet.Timestamp {
			a = accessUnit{}
			pic.needKey = true
		}
		previous = pic
		next = packet.SequenceNumber + 1
		data, bad := a.add(&packet)
		if bad {
			pic.needKey = true
		}
		if len(data) > 0 {
			pic.push(data)
		}
	}
}
