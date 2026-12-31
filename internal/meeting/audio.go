package meeting

import (
	"context"
	"errors"
	"io"
	"math"
	"net"
	"runtime"
	"sync/atomic"
	"time"

	"github.com/ddy314/gomeet/internal/aec"
	"github.com/ddy314/gomeet/internal/voice"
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

	// Bound TCP bursts and UDP repairs independently of startup delay.
	streamFrames    = 28
	datagramFrames  = 36                      // 500 ms blackout plus a round trip and scheduling jitter
	minPlayoutDelay = frameTime + frameTime/2 // one redundant copy plus 10 ms jitter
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

type voiceOptions struct {
	ssm      bool
	disabled bool
	profile  *voice.Profile
	gpu      bool
}

type microphone struct {
	rec   *audiocapture.Recorder
	input *gain
	stop  context.CancelFunc
	done  chan error
	meter meter

	desired atomic.Pointer[voiceOptions]
	// Only the capture goroutine touches filter history or GPU resources.
	active *voiceOptions
	stream *voice.Stream
}

func openMicrophone(backend audiocapture.Backend, id string) (*audiocapture.Recorder, error) {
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
	return rec, nil
}

// Capture only while unmuted. One encoder feeds the same local track on all
// connections, and muting drops the capture handle and the encoder state.
func startMic(parent context.Context, backend audiocapture.Backend, audio Audio, track *webrtc.TrackLocalStaticSample, input *gain, reference *aec.Reference) (*microphone, error) {
	encoder, err := opus.NewEncoder(opus.WithApplication(opus.ApplicationVoIP), opus.WithBitrate(voiceBitrate))
	if err != nil {
		return nil, err
	}
	rec, err := openMicrophone(backend, audio.Microphone)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	mic := &microphone{rec: rec, input: input, stop: cancel, done: make(chan error, 1)}
	mic.configure(audio)
	go func() { mic.done <- mic.run(ctx, encoder, track, reference); close(mic.done) }()
	return mic, nil
}

func (m *microphone) configure(audio Audio) {
	next := voiceOptions{disabled: audio.NoiseDisabled, gpu: audio.VoiceGPU, ssm: audio.VoiceSSM}
	if audio.VoiceEnabled && audio.Voice.Valid() {
		next.disabled = false
		next.profile = audio.Voice
	}
	if prev := m.desired.Load(); prev == nil || *prev != next {
		m.desired.Store(&next)
	}
}

func (m *microphone) closeStream() {
	if m.stream != nil {
		m.stream.Close()
		m.stream = nil
	}
}

func (m *microphone) processInput(pcm *[frameSize]float32) {
	opts := m.desired.Load()
	// Zero configuration is generic speech denoising. Switch only on
	// frame boundaries, without reopening the microphone or encoder.
	if opts != m.active || (m.stream == nil && opts == nil) {
		previous := m.active
		m.active = opts
		if opts == nil {
			opts = &voiceOptions{}
		}
		if opts.disabled {
			m.closeStream()
		} else if m.stream == nil {
			m.stream = voice.NewModel(opts.profile, opts.gpu, opts.ssm)
		} else {
			m.stream.SetProfile(opts.profile)
			if previous == nil || opts.ssm != previous.ssm || opts.gpu != previous.gpu {
				m.stream.SelectModel(opts.ssm, opts.gpu)
			}
		}
	}
	if m.stream != nil {
		m.stream.Apply(pcm)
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

func (m *microphone) run(ctx context.Context, enc *opus.Encoder, track *webrtc.TrackLocalStaticSample, reference *aec.Reference) error {
	defer m.closeStream()
	echo := aec.Open(reference)
	defer echo.Close()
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
		echo.Process(&pcm)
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
	computerSound bool // Immutable after the track is published.
	ctx           context.Context
	packets       chan *rtp.Packet
	lastDecoded   *atomic.Int64
	decoder       opus.Decoder
	meter         *meter
	buffer        map[uint16]*rtp.Packet
	next          uint16
	deadline      time.Time
	lost          int

	// All playout state belongs to the decoder goroutine.
	timer         *time.Timer
	estimate      *atomic.Int32
	newest        uint16
	newestAt      time.Time
	correction    int
	delay, target time.Duration
	missedAt      time.Time
	missedSeq     uint16

	ordered     bool
	priming     bool
	recovering  bool
	playedSeq   uint16 // last actual decode, not the speculative PLC cursor
	playedStamp uint32
	playedAt    time.Time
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
		packet, err := readAudioRTP(s.ctx, track)
		if err != nil {
			return
		}
		s.pushPacket(packet)
	}
}

// ReadRTP also returns errors for individual invalid packets. OnTrack is
// called once per track, so abandoning its reader would silence the peer
// until reconnect. Back off on repeated errors from a stalled transport.
func readAudioRTP(ctx context.Context, track *webrtc.TrackRemote) (*rtp.Packet, error) {
	return retryAudioRead(ctx, func() (*rtp.Packet, error) {
		packet, _, err := track.ReadRTP()
		return packet, err
	})
}

func retryAudioRead(ctx context.Context, read func() (*rtp.Packet, error)) (*rtp.Packet, error) {
	wait := 5 * time.Millisecond
	for ctx.Err() == nil {
		packet, err := read()
		if err == nil || errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) ||
			errors.Is(err, io.ErrClosedPipe) || errors.Is(err, context.Canceled) {
			return packet, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
			wait = min(2*wait, 100*time.Millisecond)
		}
	}
	return nil, ctx.Err()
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

func (s *speaker) initialDelay() time.Duration {
	if s.ordered || s.computerSound {
		// TCP stalls and bundled computer audio benefit from more slack.
		return 2 * frameTime
	}
	return minPlayoutDelay
}

// The estimate measures original datagrams before redundancy, so
// successful repairs do not falsely indicate an uncongested network.
func (s *speaker) desiredDelay() time.Duration {
	if s.estimate != nil && !s.ordered && !s.computerSound {
		if d := s.estimate.Load(); d > 0 {
			return min(maxPlayoutDelay, time.Duration(d)*time.Millisecond)
		}
	}
	return s.initialDelay()
}

func (s *speaker) queue(p *rtp.Packet) {
	now := time.Now()
	window := cap(s.packets)
	delta := int16(p.SequenceNumber - s.next)
	empty := len(s.buffer) == 0
	fromPlayed := int16(p.SequenceNumber - s.playedSeq)
	// Consecutive PLC holds can leave the cursor on the expected
	// sequence. Its arrival should resume decoding without re-priming.
	held := delta == 0 && fromPlayed == 1
	reset := s.deadline.IsZero() || empty && (int(delta) >= window ||
		s.ordered && now.After(s.deadline) || !s.ordered && s.lost >= 2 && !held)
	if !s.ordered && delta < 0 && !s.priming && !s.deadline.IsZero() {
		// A concealed frame is not a decoded frame. If the original arrives
		// before later speech plays, keep it and charge the extra time to
		// the jitter buffer. Never replay an already decoded sequence.
		extra := -time.Duration(delta) * frameTime
		if s.lost > 0 && !s.missedAt.IsZero() && fromPlayed == 1 && (s.delay+extra <= maxPlayoutDelay || s.estimate != nil && extra <= 2*frameTime) {
			s.next = p.SequenceNumber
			s.delay = min(maxPlayoutDelay, s.delay+extra)
			s.target = max(s.target, s.delay)
			s.trimAfter = now.Add(3 * time.Second)
			s.missedAt = time.Time{}
			delta, reset = 0, false
		} else if s.missedSeq == p.SequenceNumber && !s.missedAt.IsZero() {
			// Measure reordered packets even if a newer sequence has
			// played. Neither duplicates nor permanent loss grow the target.
			late := now.Sub(s.missedAt)
			if late < maxPlayoutDelay {
				extra = (late/frameTime + 1) * frameTime
				s.target = min(maxPlayoutDelay, max(s.target, s.delay+extra))
				s.trimAfter = now.Add(3 * time.Second)
			}
			s.missedAt = time.Time{}
		}
	}
	if !s.playedAt.IsZero() && fromPlayed <= 0 {
		// Ignore delayed copies even after the timer was stopped. An
		// entirely new sequence space after a prolonged gap is a restart.
		oldStamp := s.playedStamp + uint32(int32(fromPlayed)*frameSize)
		if !empty || now.Sub(s.playedAt) < 5*frameTime || int(fromPlayed) > -window || p.Timestamp == oldStamp {
			return
		}
		s.playedAt = time.Time{}
		reset = true
	}
	if reset {
		s.priming = true
		s.recovering = false
		if !s.lastArrival.IsZero() {
			_ = s.decoder.Init(sampleRate, 1)
		}
		clear(s.buffer)
		s.next = p.SequenceNumber
		s.delay = s.desiredDelay()
		s.target = s.delay
		s.missedAt = time.Time{}
		s.deadline = now.Add(s.delay)
		s.lost = 0
	} else if delta < 0 && s.priming && int(delta) > -window {
		// During the startup cushion a repair can precede the packet
		// that woke the reader. Rewind only within the bounded window.
		for seq := range s.buffer {
			if int(uint16(seq-p.SequenceNumber)) >= window {
				return
			}
		}
		s.next = p.SequenceNumber
	} else if delta < 0 {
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
	if now.Sub(s.lastArrival) >= 4*frameTime && (s.ordered || reset && !s.lastArrival.IsZero()) {
		s.trimAfter = now.Add(5 * time.Second)
	}
	if s.estimate != nil && (reset || int16(p.SequenceNumber-s.newest) > 0) {
		s.newest, s.newestAt = p.SequenceNumber, now
	}
	s.lastArrival = now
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
	s.priming = false
	s.correction = 0
	if s.buffer[s.next] == nil && s.lost >= 2 && len(s.buffer) > 0 {
		// Two concealed frames are enough. Skip the remaining empty
		// sequence range, including across wrap, and play available audio.
		advance := uint16(cap(s.packets))
		for seq := range s.buffer {
			advance = min(advance, seq-s.next)
		}
		s.next += advance
		_ = s.decoder.Init(sampleRate, 1)
	}
	p := s.buffer[s.next]
	now := time.Now()
	desired := s.desiredDelay()
	if p == nil && s.lost < 2 && !s.ordered && (s.delay+frameTime <= desired || s.delay+frameTime <= s.target && now.Before(s.trimAfter)) {
		// At a new gap, use a bounded interval of Opus loss concealment
		// while keeping this sequence eligible. Never stall a ready frame.
		s.delay += frameTime
		s.deadline = s.deadline.Add(frameTime)
		s.lost++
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
			s.playedAt, s.playedSeq, s.playedStamp = now, p.SequenceNumber, p.Timestamp
			if s.lastDecoded != nil {
				s.lastDecoded.Store(now.UnixMilli())
			}
			s.meter.observe(dst)
			if s.estimate != nil && !s.newestAt.IsZero() && !(len(s.buffer) > 5 && quiet(dst)) {
				if len(s.buffer) >= 4 && s.buffer[s.next] != nil && now.Sub(s.newestAt)+time.Duration(int16(s.newest-s.playedSeq))*frameTime > desired+45*time.Millisecond {
					if skip := compactVoice(dst); skip > 0 {
						s.deadline = s.deadline.Add(-time.Duration(skip) * time.Second / sampleRate)
						return n - skip
					}
				}
				s.followClock(now, desired)
				return n
			}
			// After a repair burst, trim only quiet frames with consecutive
			// packets already waiting. Shorten PCM and schedule together.
			// A regular computer-audio bundle can contain five frames.
			// For unbundled voice, also drain small repair bursts.
			start, keep := 8, 4
			if !s.ordered && !s.computerSound {
				start, keep = 4, 2
			}
			if len(s.buffer) >= start {
				if !s.recovering && !s.ordered && s.delay == s.initialDelay() {
					s.trimAfter = now.Add(500 * time.Millisecond)
				}
				s.recovering = true
			} else if len(s.buffer) < keep {
				s.recovering = false
			}
			excess := (s.ordered || s.recovering) && len(s.buffer) >= keep &&
				s.buffer[s.next] != nil && s.buffer[s.next+1] != nil
			if !s.ordered && s.delay > s.initialDelay() {
				excess = s.buffer[s.next] != nil
			}
			if excess && !now.Before(s.trimAfter) && quiet(dst) {
				if !s.ordered && s.delay > desired {
					s.delay -= frameTime / 2
					s.target = s.delay
				}
				s.deadline = s.deadline.Add(-frameTime / 2)
				interval := 200 * time.Millisecond
				if s.recovering && !s.ordered {
					// With a repair backlog shorten at most every other
					// silent frame. Do not change pitch or cut speech.
					interval = 30 * time.Millisecond
				}
				s.trimAfter = now.Add(interval)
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

// Estimate available audio from the newest packet, even between arrivals.
// Correct small capture/playback clock mismatches continuously rather than
// dropping a syllable or repeatedly draining the entire jitter buffer.
const maxCorrection = 36 // 0.75 ms per 20 ms frame
func (s *speaker) followClock(now time.Time, desired time.Duration) {
	lead := now.Sub(s.newestAt) + time.Duration(int16(s.newest-s.playedSeq))*frameTime
	s.delay = max(0, min(maxPlayoutDelay, lead))
	s.target = desired
	diff := desired - lead
	s.correction = max(-maxCorrection, min(maxCorrection, int(diff*sampleRate/(8*time.Second))))
	s.deadline = s.deadline.Add(time.Duration(s.correction) * time.Second / sampleRate)
}

// Fit the decoded PCM to the same interval scheduled by followClock.
// Preserve both endpoints so the next frame begins without a jump.
func fitPCM(src []float32, correction int, scratch *[frameSize + maxCorrection]float32) []float32 {
	if correction == 0 || len(src) != frameSize {
		return src
	}
	dst := scratch[:frameSize+correction]
	scale := float64(frameSize-1) / float64(len(dst)-1)
	for i := range len(dst) - 1 {
		x := float64(i) * scale
		j := int(x)
		dst[i] = src[j] + float32(x-float64(j))*(src[j+1]-src[j])
	}
	dst[len(dst)-1] = src[frameSize-1]
	return dst
}

// Drain a repaired backlog without changing the pitch of voiced speech.
// Find matching waveforms 2–7 ms apart and crossfade across the overlap.
// No lookahead. Leave transients and weak matches to the clock controller.
func compactVoice(pcm []float32) int {
	const start, overlap = 192, 192
	best, shift := float32(.22), 0
	for lag := 96; lag <= 336; lag++ {
		var err, energy float32
		for i := start; i < start+overlap; i += 2 {
			x, y := pcm[i], pcm[i+lag]
			err += (x - y) * (x - y)
			energy += x*x + y*y
		}
		if energy > 1e-6 && err < best*energy {
			best, shift = err/energy, lag
		}
	}
	if shift == 0 {
		return 0
	}
	for i := range overlap {
		w := float32(i) / float32(overlap-1)
		pcm[start+i] += w * (pcm[start+i+shift] - pcm[start+i])
	}
	copy(pcm[start+overlap:], pcm[start+overlap+shift:])
	return shift
}
