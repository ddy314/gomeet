package meeting

import (
	"context"
	"errors"
	"io"
	"math"
	"testing"
	"time"

	"github.com/ddy314/gomeet/internal/voice"
	"github.com/egoist/mygo/plugins/audiocapture"
)

// Deliver four frames at a time. The progress callback paces this device
// without a real microphone or an eight-second sleep.
type voiceSource struct {
	sample       int
	step, closed chan struct{}
}

func (s *voiceSource) Format() audiocapture.Format {
	return audiocapture.Format{SampleRate: sampleRate, Channels: 1}
}
func (s *voiceSource) Close() error { close(s.closed); return nil }
func (s *voiceSource) Read(dst []float32) (int, error) {
	if s.sample%(4*frameSize) == 0 {
		select {
		case <-s.closed:
			return 0, io.EOF
		case <-s.step:
		}
	}
	n := min(len(dst), 4*frameSize-s.sample%(4*frameSize))
	for i := range n {
		sec := float64(s.sample+i) / sampleRate
		dst[i] = float32((.08 + .06*math.Sin(14*sec)) * math.Sin(2*math.Pi*190*sec+math.Sin(20*sec)))
	}
	s.sample += n
	return n, nil
}

func TestLocalVoiceEnrollment(t *testing.T) {
	for _, stop := range []int{0, 24, 100} {
		src := &voiceSource{step: make(chan struct{}, 1), closed: make(chan struct{})}
		src.step <- struct{}{}
		backend := audiocapture.NewFakeBackend(nil, func(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
			if req.DeviceID != "chosen" || req.SystemAudio {
				return nil, errors.New("wrong device")
			}
			return src, nil
		})
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		last := 0
		finish := make(chan struct{})
		p, err := enrollVoice(ctx, "chosen", finish, func(update EnrollProgress) {
			last++
			if update.Seconds != last*4/50 || !update.Speaking {
				t.Fatalf("progress %d: %+v", last, update)
			}
			if last == stop {
				if update.Seconds < EnrollMinimum {
					cancel()
				} else {
					close(finish)
				}
			} else if update.Seconds < EnrollTarget {
				src.step <- struct{}{}
			}
		}, backend)
		cancel()
		if stop == 24 {
			if err == nil || p != nil || last != stop {
				t.Fatal("ignored cancellation", last)
			}
		} else if err != nil || !p.Valid() || p.Version != 2 || (stop == 0 && last != 750) || (stop == 100 && last != 100) {
			t.Fatal("incomplete", last, err)
		}
		select {
		case <-src.closed:
		default:
			t.Fatal("device leaked")
		}
	}
}

func TestVoiceSwitchWhileUnmuted(t *testing.T) {
	m := microphone{input: new(gain)}
	defer m.closeStream()
	p := &voice.Profile{Version: 1, Shape: [64]float32{1, -1}}
	opts := Audio{Voice: p, VoiceEnabled: true, NoiseDisabled: true}
	var x [frameSize]float32
	x[frameSize-1] = .5
	m.configure(opts)
	m.processInput(&x)
	stream := m.stream
	if stream == nil {
		t.Fatal("profile ignored")
	}
	opts.Speaker = "other"
	m.configure(opts)
	m.processInput(&x)
	if m.stream != stream {
		t.Fatal("speaker change reset microphone model")
	}
	x[frameSize-1] = .5
	m.processInput(&x)
	opts.VoiceEnabled = false
	m.configure(opts)
	clear(x[:])
	x[12] = .25
	want := x
	m.processInput(&x)
	if m.stream != nil || x != want {
		t.Fatal("filter remained active after disable")
	}
	opts.VoiceEnabled = true
	m.configure(opts)
	clear(x[:])
	m.processInput(&x)
	if x != [frameSize]float32{} || m.stream == stream {
		t.Fatal("leaked audio from old stream")
	}
}

func TestEnrollmentBlockedRead(t *testing.T) {
	for _, mode := range []string{"finish", "cancel", "deadline"} {
		t.Run(mode, func(t *testing.T) {
			src := &voiceSource{step: make(chan struct{}, 1), closed: make(chan struct{})}
			src.step <- struct{}{}
			backend := audiocapture.NewFakeBackend(nil, func(audiocapture.StreamRequest) (audiocapture.Stream, error) {
				return src, nil
			})
			deadline := 3 * time.Second
			if mode == "deadline" {
				deadline = time.Second
			}
			ctx, cancel := context.WithTimeout(t.Context(), deadline)
			defer cancel()
			finish := make(chan struct{})
			stalled := false
			p, err := enrollVoice(ctx, "chosen", finish, func(update EnrollProgress) {
				if update.Seconds < EnrollMinimum {
					src.step <- struct{}{}
					return
				}
				// Stop feeding the device. Signal only once ReadFloat32 has
				// had a chance to wait for the next sample.
				stalled = true
				switch mode {
				case "finish":
					time.AfterFunc(20*time.Millisecond, func() { close(finish) })
				case "cancel":
					time.AfterFunc(20*time.Millisecond, cancel)
				}
			}, backend)
			if !stalled {
				t.Fatal("did not reach eight seconds of speech")
			}
			if mode == "finish" {
				if err != nil || !p.Valid() || ctx.Err() != nil {
					t.Fatalf("blocked manual completion: %v", err)
				}
			} else if p != nil || err != ctx.Err() || err == nil {
				t.Fatalf("parent cancellation returned profile=%v, error=%v", p != nil, err)
			}
			select {
			case <-src.closed:
			default:
				t.Fatal("capture still open")
			}
		})
	}
}

func TestBackendSwitchPreservesWindow(t *testing.T) {
	// A GPU request with an unavailable device uses the CPU. Switching
	// back to explicit CPU must preserve the last 10 ms even in this case.
	m := microphone{input: new(gain), active: &voiceOptions{gpu: true}, stream: voice.New(nil, false)}
	defer m.closeStream()
	m.desired.Store(m.active)
	var x [frameSize]float32
	x[900] = .5
	m.processInput(&x)
	before := m.stream
	m.configure(Audio{})
	clear(x[:])
	m.processInput(&x)
	if m.stream != before || x[900+voice.Delay-frameSize] < .1 {
		t.Fatal("switch discarded a pending sample or reset the denoiser")
	}
}

func TestMicrophoneModelSwitch(t *testing.T) {
	m := microphone{input: new(gain)}
	defer m.closeStream()
	opt := Audio{VoiceEnabled: true, Voice: &voice.Profile{Version: 1, Shape: [64]float32{1, -1}}}
	m.configure(opt)
	var frame [frameSize]float32
	m.processInput(&frame)
	s := m.stream
	for _, mode := range []bool{true, false, true} {
		clear(frame[:])
		frame[frameSize-20] = .5
		m.processInput(&frame)
		clear(frame[:])
		opt.VoiceSSM = mode
		m.configure(opt)
		m.processInput(&frame)
		if m.stream != s || m.active.ssm != mode || frame[voice.Delay-20] == 0 {
			t.Fatal("changing the enhancer reset the microphone or lost the delayed impulse")
		}
	}
}
