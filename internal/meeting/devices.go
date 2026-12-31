package meeting

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ddy314/gomeet/internal/aec"
	"github.com/ddy314/gomeet/internal/voice"
	"github.com/egoist/mygo/plugins/audiocapture"
	ma "github.com/intermernet/gominiaudio"
)

// Empty IDs follow the system default. An explicit choice must still exist
// when opened, especially for input where silently substituting is unsafe.
type Audio struct {
	Voice         *voice.Profile
	VoiceEnabled  bool
	VoiceGPU      bool
	VoiceSSM      bool
	NoiseDisabled bool
	Microphone    string
	Speaker       string
	Disabled      bool
}

type Device struct {
	ID, Name string
	Default  bool
}

type Devices struct {
	Speakers, Microphones []Device
}

func audioContext() (*ma.Context, error) {
	return ma.InitContext([]ma.Backend{ma.BackendWASAPI, ma.BackendPulseAudio}, nil)
}

func endpoints(ctx *ma.Context, kind ma.DeviceType) ([]Device, error) {
	items, err := ctx.Devices(kind)
	if err != nil {
		return nil, err
	}
	var list []Device
	override := ""
	if runtime.GOOS == "linux" {
		override = os.Getenv("PULSE_SINK")
		if kind == ma.DeviceTypeCapture {
			override = os.Getenv("PULSE_SOURCE")
		}
	}
	for _, item := range items {
		id := item.ID.String()
		if id == "" || (kind == ma.DeviceTypeCapture && strings.HasSuffix(id, ".monitor")) {
			continue
		}
		if override != "" {
			item.IsDefault = id == override
		}
		if item.Name == "" {
			item.Name = id
		}
		list = append(list, Device{ID: id, Name: item.Name, Default: item.IsDefault})
	}
	return list, nil
}

func ListDevices() (Devices, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	ctx, err := audioContext()
	if err != nil {
		return Devices{}, err
	}
	defer ctx.Uninit()
	out, e1 := endpoints(ctx, ma.DeviceTypePlayback)
	in, e2 := endpoints(ctx, ma.DeviceTypeCapture)
	return Devices{Speakers: out, Microphones: in}, errors.Join(e1, e2)
}

func openDevice(kind ma.DeviceType, id string, cb ma.DeviceCallbacks) (func(), error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	ctx, err := audioContext()
	if err != nil {
		return nil, err
	}
	cfg := ma.DeviceConfigInit(kind)
	cfg.SampleRate = sampleRate
	cfg.PeriodSizeInFrames = frameSize / 2
	cfg.Periods = 4
	sub := &cfg.Playback
	if kind == ma.DeviceTypeCapture {
		sub = &cfg.Capture
	}
	sub.Channels, sub.Format = 1, ma.FormatF32
	if id != "" || (runtime.GOOS == "linux" && os.Getenv("PULSE_SINK") != "" && kind == ma.DeviceTypePlayback) {
		list, err := endpoints(ctx, kind)
		if err != nil {
			ctx.Uninit()
			return nil, err
		}
		for _, endpoint := range list {
			if endpoint.ID == id || (id == "" && endpoint.Default) {
				var value ma.DeviceID
				copy(value[:], endpoint.ID)
				sub.DeviceID = &value
				break
			}
		}
		if sub.DeviceID == nil {
			ctx.Uninit()
			return nil, audiocapture.ErrDeviceNotFound
		}
	}
	dev, err := ma.InitDevice(ctx, cfg, cb)
	if err != nil {
		ctx.Uninit()
		return nil, err
	}
	stop := func() { dev.Uninit(); ctx.Uninit() }
	if err = dev.Start(); err != nil {
		stop()
		return nil, err
	}
	return stop, nil
}

// MyGo supports WASAPI endpoint IDs and the default PulseAudio microphone.
// Supply a source by name for the other PulseAudio (including PipeWire) inputs.
type namedCapture struct{}

func (namedCapture) Devices() ([]audiocapture.Device, error) {
	list, err := ListDevices()
	var result []audiocapture.Device
	for _, d := range list.Microphones {
		result = append(result, audiocapture.Device{ID: d.ID, Name: d.Name, IsDefault: d.Default, Kind: audiocapture.KindMicrophone})
	}
	return result, err
}

type captureStream struct {
	pcm           *audiocapture.RingBuffer
	ready, closed chan struct{}
	stop          func()
	once          sync.Once
}

func (namedCapture) Open(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
	if req.DeviceID == "" || req.SystemAudio {
		return nil, audiocapture.ErrDeviceNotFound
	}
	s := &captureStream{pcm: audiocapture.NewRingBuffer(frameSize * 4), ready: make(chan struct{}, 1), closed: make(chan struct{})}
	stop, err := openDevice(ma.DeviceTypeCapture, req.DeviceID, ma.DeviceCallbacks{Data: s.write})
	if err != nil {
		return nil, err
	}
	s.stop = stop
	return s, nil
}

func (s *captureStream) Format() audiocapture.Format {
	return audiocapture.Format{SampleRate: sampleRate, Channels: 1}
}

func (s *captureStream) write(_ *ma.Device, _, in []byte, _ uint32) {
	var tmp [frameSize]float32
	for len(in) >= 4 {
		n := min(len(in)/4, len(tmp))
		for i := range n {
			tmp[i] = math.Float32frombits(binary.LittleEndian.Uint32(in[i*4:]))
		}
		s.pcm.Write(tmp[:n])
		in = in[n*4:]
	}
	select {
	case s.ready <- struct{}{}:
	default:
	}
}

func (s *captureStream) Read(dst []float32) (int, error) {
	timeout := time.NewTimer(3 * time.Second)
	defer timeout.Stop()
	for {
		if n := s.pcm.Read(dst); n > 0 {
			return n, nil
		}
		select {
		case <-s.closed:
			return 0, io.EOF
		case <-s.ready:
		case <-timeout.C:
			return 0, io.ErrNoProgress
		}
	}
}

func (s *captureStream) Close() error {
	s.once.Do(func() { close(s.closed); s.stop() })
	return nil
}

// All remote voices share one output. Decoders keep consuming packets while
// audio is off, so turning it back on never replays the missed conversation.
type mixer struct {
	echo           aec.Reference
	voices, shared gain
	output         gain
	wake           chan struct{}
	blocked        bool
	lastRender     atomic.Int64
	mu             sync.Mutex
	feeds          map[*speaker]*audiocapture.RingBuffer

	// Owned by the room loop. A pending open or close must not block
	// the room, and only one device worker may run at a time.
	open       func(ma.DeviceType, string, ma.DeviceCallbacks) (func(), error)
	stop       func()
	deviceDone chan struct{}
	started    time.Time
	failed     bool
	retryAt    time.Time
	backoff    time.Duration
}

func (m *mixer) play(_ context.Context, s *speaker) {
	m.mu.Lock()
	if m.feeds == nil {
		m.feeds = make(map[*speaker]*audiocapture.RingBuffer)
	}
	m.feeds[s] = audiocapture.NewRingBuffer(4 * frameSize)
	m.mu.Unlock()
	select {
	case m.wake <- struct{}{}:
	default:
	}
	defer func() { m.mu.Lock(); delete(m.feeds, s); m.mu.Unlock() }()
	var buf [frameSize]float32
	var scratch [frameSize + maxCorrection]float32
	var last time.Time
	for {
		n, err := s.Read(buf[:])
		if err != nil {
			return
		}
		pcm := fitPCM(buf[:n], s.correction, &scratch)
		m.mu.Lock()
		if !m.blocked {
			now := time.Now()
			queuePlayback(m.feeds[s], pcm, now.Sub(last) >= 2*frameTime)
			last = now
		}
		m.mu.Unlock()
	}
}

// Decoding delivers 20 ms frames. The device requests 10 ms at a time
// and can request consecutive periods in a burst. Leave one period of
// slack on startup or after a pause. Do not insert gaps merely because
// a callback finished the previous frame just before the next arrived.
func queuePlayback(feed *audiocapture.RingBuffer, pcm []float32, prime bool) {
	if prime && feed.Available() == 0 {
		var silence [frameSize / 2]float32
		feed.Write(silence[:])
	}
	feed.Write(pcm)
}

func (m *mixer) render(_ *ma.Device, out, _ []byte, _ uint32) {
	if m.lastRender.Swap(time.Now().UnixMilli()) == 0 {
		select {
		case m.wake <- struct{}{}:
		default:
		}
	}
	var buf, speech, sound [frameSize]float32
	volume := m.output.factor()
	voices, shared := m.voices.factor(), m.shared.factor()
	boostVoice, boostSound := voices*volume > 1, shared*volume > 1
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.blocked {
		clear(out)
		return
	}
	for len(out) >= 4 {
		n := min(len(out)/4, frameSize)
		clear(speech[:n])
		clear(sound[:n])
		for source, stream := range m.feeds {
			mix := speech[:n]
			if source.computerSound {
				mix = sound[:n]
			}
			// Consume even at zero gain so unmuting never replays old sound.
			read := stream.Read(buf[:n])
			for i, v := range buf[:read] {
				mix[i] += v
			}
		}
		for i, v := range speech[:n] {
			// Limit only after the two signals have summed. A silent
			// boosted channel must not compress the other channel.
			mixed := (v*voices + sound[i]*shared) * volume
			boosted := volume > 1 || boostVoice && v != 0 || boostSound && sound[i] != 0
			buf[i] = limitSample(mixed, boosted)
			binary.LittleEndian.PutUint32(out, math.Float32bits(buf[i]))
			out = out[4:]
		}
		m.echo.Render(buf[:n])
	}
}

// Device setup and teardown may wait on an unresponsive audio server.
// Cancellation immediately disconnects old callbacks from the live mixer.
func (m *mixer) startOutput(id string) {
	open := m.open
	if open == nil {
		open = openDevice
	}
	quit, done := make(chan struct{}), make(chan struct{})
	m.stop = func() { close(quit); m.echo.Reset() }
	m.deviceDone = done
	m.started = time.Now()
	m.lastRender.Store(0)
	go func() {
		defer func() {
			close(done)
			select {
			case m.wake <- struct{}{}:
			default:
			}
		}()
		stop, err := open(ma.DeviceTypePlayback, id, ma.DeviceCallbacks{Data: func(d *ma.Device, out, in []byte, frames uint32) {
			select {
			case <-quit:
				clear(out)
			default:
				m.render(d, out, in, frames)
			}
		}})
		if err == nil {
			<-quit
			stop()
		}
	}()
}

func (m *mixer) close() {
	if m.stop != nil {
		m.stop()
		m.stop = nil
	}
	m.failed = false
	m.backoff = 0
	m.retryAt = time.Time{}
}

func (m *mixer) update(audio Audio) {
	m.mu.Lock()
	active := len(m.feeds) > 0 && !audio.Disabled
	m.mu.Unlock()

	if !active {
		m.close()
	} else {
		now := time.Now()
		select {
		case <-m.deviceDone:
			m.deviceDone = nil
		default:
		}
		if m.stop != nil {
			last := m.lastRender.Load()
			if m.deviceDone == nil || (now.Sub(m.started) > 3*time.Second && now.UnixMilli()-last > 3000) {
				// Open failed, or an existing device stopped requesting audio.
				m.stop()
				m.stop = nil
				m.failed = true
				m.backoff = min(8*time.Second, max(time.Second, 2*m.backoff))
				m.retryAt = now.Add(m.backoff)
			} else if last != 0 {
				m.failed = false
				m.backoff = 0
			}
		}
		if m.stop == nil && m.deviceDone == nil && !now.Before(m.retryAt) {
			m.startOutput(audio.Speaker)
		}
	}

	m.mu.Lock()
	m.blocked = audio.Disabled || m.failed
	if m.blocked {
		for _, stream := range m.feeds {
			stream.Reset()
		}
	}
	m.mu.Unlock()
}
