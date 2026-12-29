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

	"github.com/egoist/mygo/plugins/audiocapture"
	ma "github.com/intermernet/gominiaudio"
)

// Empty IDs follow the system default. An explicit choice must still exist
// when opened, especially for input where silently substituting is unsafe.
type Audio struct {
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
	output     gain
	wake       chan struct{}
	blocked    bool
	lastRender atomic.Int64
	mu         sync.Mutex
	feeds      map[*speaker]*audiocapture.RingBuffer
	stop       func()
	failed     bool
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
	for {
		n, err := s.Read(buf[:])
		if err != nil {
			return
		}
		m.mu.Lock()
		if !m.blocked {
			m.feeds[s].Write(buf[:n])
		}
		m.mu.Unlock()
	}
}

func (m *mixer) render(_ *ma.Device, out, _ []byte, _ uint32) {
	m.lastRender.Store(time.Now().UnixMilli())
	var buf, mix [frameSize]float32
	volume := m.output.factor()
	m.mu.Lock()
	defer m.mu.Unlock()
	for len(out) >= 4 {
		n := min(len(out)/4, frameSize)
		clear(mix[:n])
		for _, stream := range m.feeds {
			read := stream.Read(buf[:n])
			for i, v := range buf[:read] {
				mix[i] += v
			}
		}
		for _, v := range mix[:n] {
			binary.LittleEndian.PutUint32(out, math.Float32bits(scale(v, volume)))
			out = out[4:]
		}
	}
}

// Only the room loop owns the device handle. Never stop a device with the
// callback lock held, as Uninit may wait for an in-flight render.
func (m *mixer) close() {
	if m.stop != nil {
		m.stop()
		m.stop = nil
	}
	m.failed = false
}

func (m *mixer) update(audio Audio) {
	if m.stop != nil && time.Now().UnixMilli()-m.lastRender.Load() > 3000 {
		m.close()
		m.failed = true
	}
	m.mu.Lock()
	active := len(m.feeds) > 0 && !audio.Disabled
	m.blocked = audio.Disabled || m.failed
	if m.blocked {
		for _, stream := range m.feeds {
			stream.Reset()
		}
	}
	m.mu.Unlock()
	if !active {
		m.close()
		return
	}
	if m.stop == nil && !m.failed {
		var err error
		m.lastRender.Store(time.Now().UnixMilli())
		m.stop, err = openDevice(ma.DeviceTypePlayback, audio.Speaker, ma.DeviceCallbacks{Data: m.render})
		m.failed = err != nil
	}
}
