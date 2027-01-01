package meeting

import (
	"bytes"
	"context"
	"image"
	"sync/atomic"
	"time"

	"github.com/ddy314/gomeet/internal/vcodec"
	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"
)

// Picture retains a single immutable image. The UI samples at its own refresh
// rate rather than posting a layout update for every decoded frame.
type Picture struct {
	meter     screenMeter
	latest    atomic.Pointer[image.RGBA]
	nv12      atomic.Pointer[vcodec.NV12]
	yuv       atomic.Pointer[image.YCbCr]
	failed    atomic.Bool
	ctx       context.Context
	started   bool
	input     chan []byte
	stop      context.CancelFunc
	presenter atomic.Pointer[vcodec.Presenter]
	refresh   atomic.Bool // direct output ended, even if the desktop has gone idle
	resumeKey bool
	needKey   bool // owned by the sole packet reader
}

// NewPicture wraps an immutable local preview; remote pictures are
// populated by the decoder as soon as a complete keyframe arrives.
func NewPicture(initial *image.RGBA) *Picture {
	p := &Picture{}
	p.latest.Store(initial)
	return p
}

// AcquireNV12 pins the displayed planes through the next bitmap update.
// Call Release even when the player has already seen this frame.
func (p *Picture) AcquireNV12() *vcodec.NV12 {
	for {
		f := p.nv12.Load()
		if f == nil || f.Retain() {
			return f
		}
	}
}

func (p *Picture) setNV12(f *vcodec.NV12) {
	if f != nil {
		p.meter.decoded()
	}
	p.nv12.Swap(f).Release()
}
func (p *Picture) YUV() *image.YCbCr {
	if f := p.AcquireNV12(); f != nil {
		defer f.Release()
		return f.YCbCr()
	}
	return p.yuv.Load()
}
func (p *Picture) Frame() *image.RGBA { return p.latest.Load() }
func (p *Picture) Failed() bool       { return p.failed.Load() }

func newDecoder(parent context.Context) *Picture {
	ctx, cancel := context.WithCancel(parent)
	return &Picture{ctx: ctx, input: make(chan []byte, 20), stop: cancel, needKey: true}
}

func (p *Picture) decode() {
	err := vcodec.DecodeVideo(p.ctx, p.input, p.setNV12, func(img *image.YCbCr) {
		p.meter.decoded()
		p.yuv.Store(img)
		p.setNV12(nil)
	}, func(img *image.RGBA) {
		p.meter.decoded()
		p.latest.Store(img)
		p.yuv.Store(nil)
		p.setNV12(nil)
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

// AttachTexture runs one native player per visible camera or screen.
func (p *Picture) AttachTexture(surface func(*vcodec.Surface) bool, ended func()) func() {
	if surface == nil {
		return nil
	}
	helper := vcodec.NewTexturePresenter(p.ctx, func(s *vcodec.Surface) bool {
		if !surface(s) {
			return false
		}
		p.meter.decoded()
		return true
	})
	if helper == nil {
		return nil
	}
	if !p.presenter.CompareAndSwap(nil, helper) {
		helper.Cancel()
		return nil
	}
	detach := func() bool {
		if !p.presenter.CompareAndSwap(helper, nil) {
			return false
		}
		if helper.Direct() {
			p.refresh.Store(true)
		}
		return true
	}
	// Retire a stalled surface when its watchdog fires, independently
	// of any driver call still unwinding on the dedicated thread.
	go helper.Run()
	go func() {
		<-helper.Done()
		if detach() {
			ended()
		}
	}()
	return func() { detach(); helper.Cancel() }
}

// We own the only sender of this buffered channel. Drop obsolete work,
// then let the fallback decoder release its device and reference frames.
// The last displayed bitmap remains valid until a fresh IDR arrives.
func (p *Picture) parkDecoder() {
	for {
		select {
		case <-p.input:
		default:
			p.input <- nil
			return
		}
	}
}

func (p *Picture) push(unit []byte) {
	helper := p.presenter.Load()
	key := (p.needKey || p.resumeKey || helper != nil) && keyUnit(unit)
	if p.needKey && !key {
		return
	}
	if helper != nil && helper.Submit(unit, key) {
		if p.started && !p.resumeKey {
			p.parkDecoder()
		}
		p.needKey = false
		p.resumeKey = true
		return
	}
	if p.failed.Load() || p.resumeKey && !key {
		return
	}
	p.resumeKey = false
	select {
	case p.input <- unit:
		if key {
			p.refresh.Store(false)
		}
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

// After stream/datagram reordering, reassemble through the marker,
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

func readVideo(t *webrtc.TrackRemote, dest *atomic.Pointer[Picture], needIDR *atomic.Bool) {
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
			if !pic.needKey {
				pic.meter.marker.Store(mark(packet.Timestamp, time.Now()))
			}
		}
		// Also catch RTP losses after relay delivery (link queue, SRTP or
		// local decode backpressure). A good IDR clears a pending request.
		if bad || len(data) > 0 {
			// A failed direct surface also needs an IDR for its fallback.
			needIDR.Store(pic.needKey || pic.resumeKey && pic.presenter.Load() == nil)
		}
	}
}
