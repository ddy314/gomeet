package meeting

import (
	"context"
	"io"
	"math"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/audio"
	"github.com/egoist/mygo/plugins/audiocapture"
	"github.com/pion/opus"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
)

const (
	sampleRate = 48000
	frameSize  = 960
	frameTime  = 20 * time.Millisecond
)

type meter struct{ lastVoice atomic.Int64 }

func (m *meter) observe(pcm []float32) {
	var power float32
	for _, v := range pcm {
		power += v * v
	}
	if power > 0.0001*float32(len(pcm)) {
		m.lastVoice.Store(time.Now().UnixMilli())
	}
}
func (m *meter) active() bool { return time.Now().UnixMilli()-m.lastVoice.Load() < 350 }

type microphone struct {
	rec   *audiocapture.Recorder
	stop  context.CancelFunc
	done  chan error
	meter meter
}

// Capture only while unmuted. One encoder feeds the same local track on all
// connections, and muting drops the capture handle and the encoder state.
func startMic(parent context.Context, backend audiocapture.Backend, track *webrtc.TrackLocalStaticSample) (*microphone, error) {
	encoder, err := opus.NewEncoder(opus.WithApplication(opus.ApplicationVoIP), opus.WithBitrate(48000))
	if err != nil {
		return nil, err
	}
	rec, err := audiocapture.Open(audiocapture.Options{
		Format: audiocapture.Format{SampleRate: sampleRate, Channels: 1}, HighPass: true,
		FrameDuration: frameTime, BufferDuration: 6 * frameTime, Backend: backend,
	})
	if err != nil {
		return nil, err
	}
	if err := rec.Start(); err != nil {
		rec.Close()
		return nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	mic := &microphone{rec: rec, stop: cancel, done: make(chan error, 1)}
	go func() { mic.done <- mic.run(ctx, encoder, track); close(mic.done) }()
	return mic, nil
}

func (m *microphone) close() {
	m.stop()
	m.rec.Close()
	<-m.done
}

func (m *microphone) run(ctx context.Context, enc *opus.Encoder, track *webrtc.TrackLocalStaticSample) error {
	var pcm [frameSize]float32
	var encoded [1276]byte
	for ctx.Err() == nil {
		for pos := 0; pos < frameSize; {
			n, err := m.rec.ReadFloat32(ctx, pcm[pos:])
			if err != nil {
				return err
			}
			pos += n
		}
		m.meter.observe(pcm[:])
		n, err := enc.EncodeFloat32(pcm[:], encoded[:])
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Pion keeps sending to healthy peers when one connection fails.
		_ = track.WriteSample(media.Sample{Data: encoded[:n], Duration: frameTime})
	}
	return ctx.Err()
}

// A speaker supplies real-time PCM to MyGo's mixer. Pace the decoder: a file
// player normally reads a second ahead, which is inappropriate for calls.
type speaker struct {
	ctx      context.Context
	packets  chan *rtp.Packet
	decoder  opus.Decoder
	meter    *meter
	buffer   map[uint16]*rtp.Packet
	next     uint16
	deadline time.Time
	lost     int
}

func newSpeaker(ctx context.Context, m *meter) *speaker {
	d, _ := opus.NewDecoderWithOutput(sampleRate, 1)
	return &speaker{ctx: ctx, packets: make(chan *rtp.Packet, 8), decoder: d, meter: m, buffer: make(map[uint16]*rtp.Packet)}
}

func (s *speaker) Channels() int           { return 1 }
func (s *speaker) SampleRate() int         { return sampleRate }
func (s *speaker) Len() int64              { return -1 }
func (s *speaker) SetPosition(int64) error { return nil }

func (s *speaker) receive(track *webrtc.TrackRemote) {
	defer close(s.packets)
	for {
		packet, _, err := track.ReadRTP()
		if err != nil {
			return
		}
		select {
		case <-s.ctx.Done():
			return
		case s.packets <- packet:
		default: // Do not accumulate stale audio when playback stalls.
		}
	}
}

func (s *speaker) queue(p *rtp.Packet) {
	delta := int16(p.SequenceNumber - s.next)
	if s.deadline.IsZero() || delta > 6 {
		clear(s.buffer)
		s.next = p.SequenceNumber
		s.deadline = time.Now().Add(2 * frameTime)
		s.lost = 0
	} else if delta < 0 {
		return
	}
	s.buffer[p.SequenceNumber] = p
}

func (s *speaker) Read(dst []float32) (int, error) {
	if len(dst) < frameSize {
		return 0, io.ErrShortBuffer
	}
	if s.deadline.IsZero() {
		select {
		case <-s.ctx.Done():
			return 0, io.EOF
		case p, ok := <-s.packets:
			if !ok {
				return 0, io.EOF
			}
			s.queue(p)
		}
	}
	timer := time.NewTimer(time.Until(s.deadline))
	defer timer.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return 0, io.EOF
		case p, ok := <-s.packets:
			if !ok {
				return 0, io.EOF
			}
			s.queue(p)
			timer.Reset(time.Until(s.deadline))
		case <-timer.C:
			return s.playFrame(dst[:frameSize]), nil
		}
	}
}

func (s *speaker) playFrame(dst []float32) int {
	p := s.buffer[s.next]
	delete(s.buffer, s.next)
	s.next++
	s.deadline = s.deadline.Add(frameTime)
	if time.Since(s.deadline) > frameTime {
		s.deadline = time.Now()
	}
	if p != nil {
		if n, err := s.decoder.DecodeToFloat32(p.Payload, dst); err == nil && n == frameSize {
			s.lost = 0
			s.meter.observe(dst)
			return n
		}
	}
	clear(dst)
	s.lost++
	if s.lost <= 2 {
		var pcm [frameSize]int16
		if s.decoder.DecodePLC(pcm[:]) == nil {
			for i, v := range pcm {
				dst[i] = float32(v) / (math.MaxInt16 + 1)
			}
		}
	} else if len(s.buffer) == 0 {
		// Long pauses (mute) don't advance the sender's sequence numbers.
		s.deadline = time.Time{}
	}
	return frameSize
}

func play(ctx context.Context, s *speaker) {
	player := audio.NewPlayer(s)
	player.Play()
	<-ctx.Done()
	player.Close()
}
