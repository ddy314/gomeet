package meeting

import (
	"context"
	"encoding/binary"
	"errors"
	"image"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ddy314/gomeet/internal/capture"
	"github.com/ddy314/gomeet/internal/vcodec"
	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"
)

const (
	camera = iota
	screen
)

type Quality int

const (
	FullHD Quality = iota
	Smooth
	HighDetail
)

var videoCodec = webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000, SDPFmtpLine: "packetization-mode=1;level-asymmetry-allowed=1;profile-level-id=42e033"}

type videoStatus struct {
	Camera bool `json:"camera,omitempty"`
	Screen bool `json:"screen,omitempty"`
	Sound  bool `json:"sound,omitempty"`
}

func (r *room) videoStatus() *videoStatus {
	return &videoStatus{Camera: r.sources[camera] != nil, Screen: r.sources[screen] != nil, Sound: r.soundSharing}
}

func (r *room) announce() error {
	r.rebalance()
	status := r.videoStatus()
	for _, p := range r.peers {
		if p.updates.enabled {
			p.updates.sent++
			buf := make([]byte, reliableMinimum)
			copy(buf, videoUpdate)
			binary.BigEndian.PutUint64(buf[4:], p.updates.sent)
			for i, on := range []bool{status.Camera, status.Screen, status.Sound} {
				if on {
					buf[12] |= 1 << i
				}
			}
			p.updates.pending = buf
			r.sendVideoUpdate(p, time.Now())
			continue
		}
		if err := r.send(toPeer(p.ID, signal{Video: status})); err != nil {
			return err
		}
	}
	return nil
}

// Older relays disconnect a receiver when a signal arrives behind a full
// video queue. Media may be dropped instead. Negotiate once in SDP, then
// send the latest snapshot on the ordered media stream until acknowledged.
const (
	videoUpdate = "\xf9GV2"
	videoAck    = "\xf9GK2"
)

type videoUpdates struct {
	enabled        bool
	sent, received uint64
	pending        []byte
	retry          time.Time
}

func (r *room) sendVideoUpdate(p *peer, now time.Time) {
	r.repairMedia(p, p.updates.pending, 0)
	p.updates.retry = now.Add(240 * time.Millisecond)
}

func (r *room) receiveVideoUpdate(p *peer, packet []byte) bool {
	if !p.updates.enabled || len(packet) < 12 {
		return false
	}
	id := binary.BigEndian.Uint64(packet[4:])
	switch string(packet[:4]) {
	case videoAck:
		if id == p.updates.sent {
			p.updates.pending = nil
		}
	case videoUpdate:
		if len(packet) != reliableMinimum || id == 0 {
			return true
		}
		if id > p.updates.received {
			p.updates.received = id
			flags := packet[12]
			p.setVideo(&videoStatus{Camera: flags&1 != 0, Screen: flags&2 != 0, Sound: flags&4 != 0})
			r.publish()
		}
		r.repairMedia(p, binary.BigEndian.AppendUint64([]byte(videoAck), id), 0)
	default:
		return false
	}
	return true
}

func (p *peer) setVideo(status *videoStatus) {
	for kind, on := range []bool{status.Camera, status.Screen} {
		if !on {
			if prev := p.video[kind].Swap(nil); prev != nil {
				prev.stop()
			}
		} else if p.video[kind].Load() == nil {
			p.video[kind].Store(newDecoder(p.ctx))
		}
	}
	p.setComputer(status.Screen && status.Sound)
}

// Allocate tracks once, so camera, screen and system audio start/stop
// independently without renegotiating the voice connection.
func (r *room) prepareVideo() error {
	var err error
	r.sound, err = webrtc.NewTrackLocalStaticSample(voiceCodec, "computer", "computer")
	if err != nil {
		return err
	}
	for i, id := range []string{"camera", "screen"} {
		t := &r.video[i]
		t.track, err = webrtc.NewTrackLocalStaticRTP(videoCodec, id, id)
		if err != nil {
			return err
		}
		t.packetizer = rtp.NewPacketizer(videoMTU, videoPT, 0, &codecs.H264Payloader{}, rtp.NewRandomSequencer(), 90000)
	}
	r.vq.start(r.ctx, func(m message) error { return r.session.writeMedia(r.conn, m) }, r.conn.Close)
	return nil
}

type videoTrack struct {
	sent       [128]atomic.Uint64
	cursor     uint8
	fast       atomic.Bool
	track      *webrtc.TrackLocalStaticRTP
	packetizer rtp.Packetizer
	mu         sync.Mutex
	last       time.Time
	done       atomic.Value // <-chan struct{} for the encoder currently writing RTP
}

func (t *videoTrack) send(ctx context.Context, q *videoQueue, unit []byte) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.done.Store(ctx.Done())
	t.fast.Store(len(unit) <= 3*shardBytes-128 && !keyUnit(unit))
	now := time.Now()
	duration := min(time.Second, max(time.Millisecond, now.Sub(t.last)))
	t.last = now
	for _, p := range t.packetizer.Packetize(unit, uint32(duration*90000/time.Second)) {
		if !q.wait(ctx) {
			return
		}
		if p.Marker {
			t.sent[int(t.cursor)%len(t.sent)].Store(mark(p.Timestamp, now))
			t.cursor++
		}
		_ = t.track.WriteRTP(p)
	}
}

type encoderFunc func(context.Context, vcodec.Options, <-chan *image.RGBA, func([]byte)) error

type screenInput func(context.Context, capture.Source, int, func(*image.RGBA)) error

// ScreenStats separates the current quality ceiling from actual H.264
// output. Neither depends on the size of the viewer's window.
type ScreenStats struct {
	Capture            vcodec.CaptureRates
	MaxHeight, MaxFPS  int
	Reduced            bool
	FPS, Kbps, BlockMS int
}

type publisher struct {
	capture                vcodec.CaptureMeter
	kind                   int
	src                    capture.Source
	quality                Quality
	sound                  bool // pending permission, owned by the room loop
	pic                    *Picture
	ctx                    context.Context
	cancel                 context.CancelFunc
	adjust                 chan vcodec.Options
	control                atomic.Pointer[vcodec.Control]
	lastKey                time.Time
	opts                   vcodec.Options
	live                   atomic.Bool
	fps                    atomic.Int32
	frames, bytes, blocked atomic.Int64
	measured               time.Time
	stats                  ScreenStats
}

// Sample once per second on the room loop. A static desktop may emit few
// or no pictures. Do not keep displaying the last busy second indefinitely.
func (v *publisher) screenStats(now time.Time) ScreenStats {
	o := v.opts
	// Tier changes can occur faster than the sample period. Keep the
	// counters across encoder replacements within this share.
	v.stats.MaxHeight, v.stats.MaxFPS = o.Height, o.FPS
	v.stats.Reduced = o.FPS < options(screen, v.quality, 1, false).FPS
	if v.measured.IsZero() {
		v.measured = now
	} else if elapsed := now.Sub(v.measured); elapsed >= time.Second {
		v.stats.Capture = v.capture.Rates(elapsed)
		v.stats.FPS = int(float64(v.frames.Swap(0))/elapsed.Seconds() + 0.5)
		v.stats.BlockMS = int(v.blocked.Swap(0))
		v.stats.Kbps = int(float64(v.bytes.Swap(0))*8/1000/elapsed.Seconds() + 0.5)
		v.measured = now
	}
	return v.stats
}

func options(kind int, q Quality, peers int, both bool) vcodec.Options {
	o := vcodec.Options{Width: 1920, Height: 1080, FPS: 60, Bitrate: 4600000}
	switch q {
	case Smooth:
		o = vcodec.Options{Width: 1280, Height: 720, FPS: 30, Bitrate: 1800000}
	case HighDetail:
		o = vcodec.Options{Width: 2560, Height: 1440, FPS: 60, Bitrate: 6200000}
	}
	if kind == camera {
		o = vcodec.Options{Camera: true, Width: 1280, Height: 720, FPS: 30, Bitrate: 1300000}
		if both || peers >= 3 {
			o.Width, o.Height, o.FPS, o.Bitrate = 640, 360, 20, 540000
		}
	}
	// Every viewer receives an encrypted copy. Keep the selected desktop
	// dimensions even when viewers join or the presenter enables a camera.
	budget := o.Bitrate
	switch {
	case peers >= 4:
		budget = 320000
		if both {
			budget = 180000
		}
	case peers == 3:
		budget = 1800000 / peers
	case peers == 2:
		budget = 3100000 / peers
	}
	if kind == screen {
		return limitScreen(o, budget)
	}
	o.Bitrate = min(o.Bitrate, budget)
	if peers >= 4 {
		o.FPS = 10
		if both {
			o.FPS = 6
		}
	} else if peers == 3 {
		o.FPS = 15
	}
	return o
}

func (v *publisher) resize(peers int, both bool, level int) int {
	// The pacer already reserves headroom for keyframes and transport
	// overhead. A higher sustained encoder target can block an entire
	// refresh behind the local byte limiter even on an idle connection.
	next := adapt(options(v.kind, v.quality, peers, both), level)
	if next == v.opts {
		return next.Bitrate
	}
	previous := v.opts
	v.opts = next
	v.fps.Store(int32(next.FPS))
	previous.Bitrate = next.Bitrate
	if previous == next && v.control.Load().Apply(vcodec.Update{Bitrate: next.Bitrate}) {
		return next.Bitrate
	}
	v.replaceEncoder(next)
	return next.Bitrate
}

func (v *publisher) requestIDR() {
	if v.adjust == nil || v.opts.Bitrate == 0 || time.Since(v.lastKey) < 350*time.Millisecond {
		return
	}
	v.lastKey = time.Now()
	if !v.control.Load().Apply(vcodec.Update{Bitrate: v.opts.Bitrate, Key: true}) && v.live.Load() {
		v.replaceEncoder(v.opts)
	}
}

func (v *publisher) replaceEncoder(next vcodec.Options) {
	select {
	case <-v.adjust:
	default:
	}
	v.adjust <- next
}

func (s *Session) Camera(enabled bool) {
	s.enqueue(func(r *room) error {
		if !enabled {
			return r.stopVideo(camera)
		}
		return r.startVideo(camera, capture.Source{}, FullHD, false)
	})
}

func (s *Session) Share(src capture.Source, q Quality, sound bool) {
	s.enqueue(func(r *room) error { return r.startVideo(screen, src, q, sound) })
}
func (s *Session) StopShare() {
	s.enqueue(func(r *room) error { r.videoWarning = ""; return r.stopVideo(screen) })
}

func (r *room) startVideo(kind int, src capture.Source, q Quality, sound bool) error {
	if r.sources[kind] != nil {
		return nil
	}
	if kind == screen && sound && r.audio.Disabled {
		r.videoWarning = "请先启用电脑音频，再共享声音。"
		return nil
	}
	r.videoWarning = ""
	ctx, stop := context.WithCancel(r.ctx)
	v := &publisher{kind: kind, src: src, quality: q, sound: sound, pic: NewPicture(nil), ctx: ctx, cancel: stop, adjust: make(chan vcodec.Options, 1)}
	if kind == camera {
		v.pic = newDecoder(ctx)
	}
	r.sources[kind] = v
	go v.run(r)
	return r.announce()
}

func (r *room) stopVideo(kind int) error {
	v := r.sources[kind]
	if v == nil {
		return nil
	}
	v.cancel()
	if kind == screen {
		r.stopSound()
	}
	r.sources[kind] = nil
	return r.announce()
}

// Anchor capture to a running deadline. Measuring from the previous
// callback drops an entire frame after even a short scheduling delay.
type captureClock struct {
	next   time.Time
	period time.Duration
}

func (c *captureClock) accept(now time.Time, fps int32) bool {
	period := time.Second / time.Duration(max(1, fps))
	if c.period != period || now.Sub(c.next) > period/2 {
		c.period, c.next = period, now
	}
	if now.Add(period / 4).Before(c.next) {
		return false
	}
	c.next = c.next.Add(period)
	return true
}

func (v *publisher) run(r *room) {
	var direct capture.Direct
	var frames chan *image.RGBA
	var warning string
	captureDone := make(chan error, 1)
	input := r.session.capture
	if v.kind == screen && input == nil {
		var err error
		direct, err = capture.OpenDirect(v.ctx, v.src)
		if err != nil {
			v.finish(r, err.Error())
			return
		}
		if direct != nil {
			defer direct.Close()
		}
		input = capture.Stream
	}
	// Keep one raw capture alive across encoder restarts, and only
	// allocate its queue when the direct path is unavailable.
	startFrames := func() {
		frames = make(chan *image.RGBA, 1)
		fps := options(screen, v.quality, 1, false).FPS
		go func() {
			var clock captureClock
			captureDone <- input(v.ctx, v.src, fps, func(img *image.RGBA) {
				if img == nil || v.ctx.Err() != nil {
					return
				}
				if !clock.accept(time.Now(), v.fps.Load()) {
					return
				}
				v.pic.latest.Store(img)
				select {
				case <-frames:
				default:
				}
				select {
				case frames <- img:
				default:
				}
			})
		}()
	}
	var encoderDone chan error
	var stop context.CancelFunc
	defer func() {
		if stop != nil {
			stop()
		}
	}()
outer:
	for {
		select {
		case <-v.ctx.Done():
			return
		case err := <-captureDone:
			if err != nil {
				warning = err.Error()
			}
			break outer
		case err := <-encoderDone:
			if err != nil && !errors.Is(err, context.Canceled) {
				warning = "屏幕编码失败，请检查视频组件或尝试流畅模式。"
				if v.kind == camera {
					warning = "无法打开摄像头，请检查设备、系统权限和视频组件。"
				}
			}
			break outer
		case opt := <-v.adjust:
			if stop != nil {
				stop()
				<-encoderDone
			}
			if v.ctx.Err() != nil {
				return
			}
			child, cancel := context.WithCancel(v.ctx)
			ctl := &vcodec.Control{Capture: &v.capture}
			child = vcodec.WithControl(child, ctl)
			v.control.Store(ctl)
			stop = cancel
			encoderDone = make(chan error, 1)
			go func(done chan error) {
				emit := func(unit []byte) {
					if child.Err() != nil {
						return
					}
					if v.live.CompareAndSwap(false, true) && v.kind == screen {
						r.session.enqueue(func(r *room) error {
							if r.sources[screen] == v && v.sound && !r.audio.Disabled && !r.soundSharing {
								r.startSound(v)
								return r.announce()
							}
							return nil
						})
					}
					if v.kind == camera {
						v.pic.push(unit)
					} else {
						v.frames.Add(1)
						v.bytes.Add(int64(len(unit)))
					}
					start := time.Now()
					r.video[v.kind].send(child, &r.vq, unit)
					if v.kind == screen {
						ms := time.Since(start).Milliseconds()
						if ms > v.blocked.Load() {
							v.blocked.Store(ms)
						}
					}
				}
				// Resize waits for this worker before the next one starts.
				if direct != nil && frames == nil {
					err := direct.Encode(child, opt, emit)
					if !errors.Is(err, capture.ErrFallback) || child.Err() != nil {
						done <- err
						return
					}
				}
				if v.kind == screen && frames == nil {
					startFrames()
				}
				done <- r.session.encode(child, opt, frames, emit)
			}(encoderDone)
		}
	}
	v.finish(r, warning)
}

func (v *publisher) finish(r *room, warning string) {
	v.cancel()
	r.session.enqueue(func(r *room) error {
		if r.sources[v.kind] != v {
			return nil
		}
		r.videoWarning = warning
		return r.stopVideo(v.kind)
	})
}
