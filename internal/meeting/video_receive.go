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
	for {
		i := bytes.Index(unit, []byte{0, 0, 1})
		if i < 0 || i+3 >= len(unit) {
			return false
		}
		unit = unit[i+3:]
		if unit[0]&31 == 5 {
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
	depacketizer codecs.H264Packet
	data         []byte
	stamp        uint32
	seq          uint16
	received     int
	broken       bool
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
	if !a.broken {
		part, err := a.depacketizer.Unmarshal(packet.Payload)
		if err != nil {
			a.broken = true
		} else {
			a.data = append(a.data, part...)
		}
	}
	if !packet.Marker {
		return nil, a.broken
	}
	data, bad := a.data, a.broken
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
	for {
		packet, _, err := t.ReadRTP()
		if err != nil {
			return
		}
		pic := dest.Load()
		if pic == nil {
			previous = nil
			continue
		}
		if pic != previous || packet.SequenceNumber != next {
			a = accessUnit{}
			pic.needKey = true
		}
		previous = pic
		next = packet.SequenceNumber + 1
		data, bad := a.add(packet)
		if bad {
			pic.needKey = true
		}
		if len(data) > 0 {
			pic.push(data)
		}
	}
}
