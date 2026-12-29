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
	sampleRate   = 48000
	voiceBitrate = 48000
	quietBitrate = 16000
	frameSize    = 960
	frameTime    = 20 * time.Millisecond

	// Allow a delayed TCP read to deliver half a second of speech at once.
	// This is a ceiling on the backlog, not the initial playout delay.
	streamFrames    = 28
	datagramFrames  = 8
	minPlayoutDelay = 2 * frameTime // wait for one redundant copy plus scheduling jitter
	maxPlayoutDelay = 4 * frameTime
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
	input *gain
	stop  context.CancelFunc
	done  chan error
	meter meter

	noiseDisabled atomic.Bool
	reducer       noiseReducer // owned by the capture goroutine
}

// Capture only while unmuted. One encoder feeds the same local track on all
// connections, and muting drops the capture handle and the encoder state.
func startMic(parent context.Context, backend audiocapture.Backend, id string, track *webrtc.TrackLocalStaticSample, input *gain, noiseDisabled bool) (*microphone, error) {
	encoder, err := opus.NewEncoder(opus.WithApplication(opus.ApplicationVoIP), opus.WithBitrate(voiceBitrate))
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
	mic := &microphone{rec: rec, input: input, stop: cancel, done: make(chan error, 1)}
	mic.setNoiseReduction(!noiseDisabled)
	go func() { mic.done <- mic.run(ctx, encoder, track); close(mic.done) }()
	return mic, nil
}

func (m *microphone) setNoiseReduction(enabled bool) {
	m.noiseDisabled.Store(!enabled)
}

func (m *microphone) processInput(pcm *[frameSize]float32) {
	if !m.noiseDisabled.Load() {
		m.reducer.apply(pcm)
	} else {
		// Drop filter history so re-enabling cannot replay old audio.
		m.reducer = noiseReducer{}
	}
	m.input.apply(pcm[:])
}

func (m *microphone) close() {
	m.stop()
	// A broken backend can block in Close. Stop transmission first and
	// give a healthy device time to release before reopening it.
	closed := make(chan struct{})
	go func() {
		m.rec.Close()
		close(closed)
	}()
	<-m.done
	select {
	case <-closed:
	case <-time.After(250 * time.Millisecond):
	}
}

func (m *microphone) run(ctx context.Context, enc *opus.Encoder, track *webrtc.TrackLocalStaticSample) error {
	var pcm [frameSize]float32
	var encoded [1276]byte
	var rate voiceRate
	// Silence still delivers samples. Only a stalled recorder should
	// trigger the same recovery path as a stalled named PulseAudio source.
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	const stall = 3 * time.Second
	watch := time.AfterFunc(stall, func() { cancel(io.ErrNoProgress) })
	defer watch.Stop()
	for ctx.Err() == nil {
		for pos := 0; pos < frameSize; {
			n, err := m.rec.ReadFloat32(ctx, pcm[pos:])
			if ctx.Err() != nil {
				return context.Cause(ctx)
			}
			if err != nil {
				return err
			}
			if n == 0 {
				return io.ErrNoProgress
			}
			watch.Reset(stall)
			pos += n
		}
		m.processInput(&pcm)
		m.meter.observe(pcm[:])
		if err := rate.update(enc, pcm[:]); err != nil {
			return err
		}
		n, err := enc.EncodeFloat32(pcm[:], encoded[:])
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		// Pion keeps sending to healthy peers when one connection fails.
		_ = track.WriteSample(media.Sample{Data: encoded[:n], Duration: frameTime})
	}
	return context.Cause(ctx)
}

// Reduce the encoder budget only after 200 ms of near-silence. Keep the
// packet cadence and restore the full rate before encoding the first sound.
type voiceRate struct{ quietFrames int }

func (r *voiceRate) update(enc *opus.Encoder, pcm []float32) error {
	const threshold = 10
	if quiet(pcm) {
		if r.quietFrames < threshold {
			r.quietFrames++
			if r.quietFrames == threshold {
				return enc.SetBitrate(quietBitrate)
			}
		}
		return nil
	}
	reduced := r.quietFrames == threshold
	r.quietFrames = 0
	if reduced {
		return enc.SetBitrate(voiceBitrate)
	}
	return nil
}

// A speaker supplies real-time PCM to the room mixer. Pace the decoder: a file
// player normally reads a second ahead, which is inappropriate for calls.
type speaker struct {
	ctx         context.Context
	packets     chan *rtp.Packet
	lastDecoded *atomic.Int64
	decoder     opus.Decoder
	meter       *meter
	buffer      map[uint16]*rtp.Packet
	next        uint16
	deadline    time.Time
	lost        int

	// All playout state belongs to the decoder goroutine.
	timer         *time.Timer
	delay, target time.Duration
	missedAt      time.Time
	missedSeq     uint16

	ordered     bool
	lastArrival time.Time
	trimAfter   time.Time
}

func newSpeaker(ctx context.Context, m *meter, ordered bool) *speaker {
	d, _ := opus.NewDecoderWithOutput(sampleRate, 1)
	capacity := datagramFrames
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
		s.pushPacket(packet)
	}
}

func (s *speaker) pushPacket(packet *rtp.Packet) {
	select {
	case <-s.ctx.Done():
		return
	case s.packets <- packet:
	default:
		// Playback was stalled. Prefer the newest audio on recovery.
		select {
		case <-s.packets:
		default:
		}
		s.packets <- packet // sole producer, at least one slot is free
	}
}

func (s *speaker) queue(p *rtp.Packet) {
	now := time.Now()
	delta := int16(p.SequenceNumber - s.next)
	window := datagramFrames
	reset := delta >= datagramFrames && len(s.buffer) == 0
	if s.ordered {
		window = streamFrames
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
		s.delay = minPlayoutDelay
		s.target = s.delay
		s.missedAt = time.Time{}
		s.deadline = now.Add(s.delay)
		s.lost = 0
	} else if delta < 0 {
		// Only an actual late arrival is evidence that more time would
		// help. A lost packet, a duplicate or a mute cannot inflate delay.
		if !s.ordered && s.missedSeq == p.SequenceNumber && !s.missedAt.IsZero() {
			late := now.Sub(s.missedAt)
			if late < maxPlayoutDelay {
				extra := (late/frameTime + 1) * frameTime
				s.target = min(maxPlayoutDelay, max(s.target, s.delay+extra))
				s.trimAfter = now.Add(3 * time.Second)
			}
			s.missedAt = time.Time{}
		}
		return
	} else if int(delta) >= window {
		// Slide the window instead of flushing the entire burst. A large
		// jump with no overlap is a discontinuity, not a queue of silence.
		s.next = p.SequenceNumber - uint16(window-1)
		for seq := range s.buffer {
			if int(uint16(seq-s.next)) >= window {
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
	if s.timer == nil {
		s.timer = time.NewTimer(time.Until(s.deadline))
	} else {
		s.timer.Reset(time.Until(s.deadline))
	}
	defer s.timer.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return 0, io.EOF
		case p, ok := <-s.packets:
			if !ok {
				return 0, io.EOF
			}
			due := s.deadline
			s.queue(p)
			if s.deadline != due {
				s.timer.Reset(time.Until(s.deadline))
			}
		case <-s.timer.C:
			// A CPU hitch can make the timer and a batch of packets ready
			// together. Consume the bounded backlog before declaring loss.
			due := s.deadline
			for range len(s.packets) {
				select {
				case p, ok := <-s.packets:
					if !ok {
						return 0, io.EOF
					}
					s.queue(p)
				default:
				}
			}
			if !s.deadline.Equal(due) && time.Now().Before(s.deadline) {
				s.timer.Reset(time.Until(s.deadline))
				continue
			}
			return s.playFrame(dst[:frameSize]), nil
		}
	}
}

func (s *speaker) playFrame(dst []float32) int {
	p := s.buffer[s.next]
	now := time.Now()
	if p == nil && !s.ordered && s.delay+frameTime <= s.target && now.Before(s.trimAfter) {
		// At a new gap, use a bounded interval of Opus loss concealment
		// while keeping this sequence eligible. Never stall a ready frame.
		s.delay += frameTime
		s.deadline = s.deadline.Add(frameTime)
		s.conceal(dst)
		return frameSize
	}
	if p == nil {
		s.missedSeq, s.missedAt = s.next, now
	}
	delete(s.buffer, s.next)
	s.next++
	s.deadline = s.deadline.Add(frameTime)
	if now.Sub(s.deadline) > frameTime {
		s.deadline = now
	}
	if p != nil {
		if n, err := s.decoder.DecodeToFloat32(p.Payload, dst); err == nil && n == frameSize {
			s.lost = 0
			if s.lastDecoded != nil {
				s.lastDecoded.Store(now.UnixMilli())
			}
			s.meter.observe(dst)
			// Once arrivals have settled, recover latency gradually during
			// quiet passages. Shorten the PCM and its schedule together.
			excess := len(s.buffer) >= 4
			if !s.ordered {
				excess = len(s.buffer) > 0 && s.delay > minPlayoutDelay
			}
			if excess && now.After(s.trimAfter) && quiet(dst) {
				if !s.ordered {
					s.delay -= frameTime / 2
					s.target = s.delay
				}
				s.deadline = s.deadline.Add(-frameTime / 2)
				s.trimAfter = now.Add(200 * time.Millisecond)
				return n / 2
			}
			return n
		}
	}
	clear(dst)
	s.lost++
	if s.lost <= 2 {
		s.conceal(dst)
	} else if len(s.buffer) == 0 {
		// Long pauses (mute) don't advance the sender's sequence numbers.
		s.deadline = time.Time{}
	}
	return frameSize
}

func (s *speaker) conceal(dst []float32) {
	var pcm [frameSize]int16
	if s.decoder.DecodePLC(pcm[:]) != nil {
		clear(dst)
		return
	}
	for i, v := range pcm {
		dst[i] = float32(v) / (math.MaxInt16 + 1)
	}
}

func quiet(pcm []float32) bool {
	for _, x := range pcm {
		if x > 0.003 || x < -0.003 {
			return false
		}
	}
	return true
}
