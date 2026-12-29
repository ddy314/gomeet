package meeting

import (
	"context"
	"io"
	"math"
	"runtime"
	"sync/atomic"
	"time"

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

	// Allow a delayed TCP read to deliver half a second of speech at once.
	// This is a ceiling on the backlog, not the initial playout delay.
	streamFrames = 28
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
func startMic(parent context.Context, backend audiocapture.Backend, id string, track *webrtc.TrackLocalStaticSample) (*microphone, error) {
	encoder, err := opus.NewEncoder(opus.WithApplication(opus.ApplicationVoIP), opus.WithBitrate(48000))
	if err != nil {
		return nil, err
	}
	if backend == nil && id != "" && runtime.GOOS == "linux" {
		backend = namedCapture{}
	}
	rec, err := audiocapture.Open(audiocapture.Options{DeviceID: id,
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

// A speaker supplies real-time PCM to the room mixer. Pace the decoder: a file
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

	ordered     bool
	lastArrival time.Time
	trimAfter   time.Time
}

func newSpeaker(ctx context.Context, m *meter, ordered bool) *speaker {
	d, _ := opus.NewDecoderWithOutput(sampleRate, 1)
	capacity := 8
	if ordered {
		capacity = streamFrames
	}
	return &speaker{
		ctx: ctx, packets: make(chan *rtp.Packet, capacity), decoder: d, meter: m,
		buffer: make(map[uint16]*rtp.Packet), ordered: ordered,
	}
}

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
	now := time.Now()
	delta := int16(p.SequenceNumber - s.next)
	reset := delta > 6
	if s.ordered {
		// A burst only shifts the clock if playback actually ran dry.
		reset = len(s.buffer) == 0 && now.After(s.deadline)
		if now.Sub(s.lastArrival) >= 4*frameTime {
			s.trimAfter = now.Add(5 * time.Second)
		}
		s.lastArrival = now
	}
	if s.deadline.IsZero() || reset {
		clear(s.buffer)
		s.next = p.SequenceNumber
		s.deadline = now.Add(2 * frameTime)
		s.lost = 0
	} else if delta < 0 {
		return
	} else if s.ordered && delta >= streamFrames {
		// Slide the window instead of flushing the entire burst. A large
		// jump with no overlap is a discontinuity, not a queue of silence.
		s.next = p.SequenceNumber - (streamFrames - 1)
		for seq := range s.buffer {
			if uint16(seq-s.next) >= streamFrames {
				delete(s.buffer, seq)
			}
		}
		if len(s.buffer) == 0 {
			s.next = p.SequenceNumber
		}
	}
	s.buffer[p.SequenceNumber] = p
}

func (s *speaker) Read(dst []float32) (int, error) {
	if len(dst) < frameSize {
		return 0, io.ErrShortBuffer
	}
	// A stalled TCP stream will deliver the pending frames in order. Wait
	// for them without declaring packet loss or advancing the RTP sequence.
	for s.deadline.IsZero() || (s.ordered && len(s.buffer) == 0) {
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
			// Once arrivals have settled, recover latency gradually during
			// quiet passages. Shorten the PCM and its schedule together.
			if s.ordered && len(s.buffer) >= 4 && time.Now().After(s.trimAfter) && quiet(dst) {
				s.deadline = s.deadline.Add(-frameTime / 2)
				s.trimAfter = time.Now().Add(200 * time.Millisecond)
				return n / 2
			}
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

func quiet(pcm []float32) bool {
	for _, x := range pcm {
		if x > 0.003 || x < -0.003 {
			return false
		}
	}
	return true
}
