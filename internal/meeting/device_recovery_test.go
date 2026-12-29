package meeting

import (
	"encoding/binary"
	"errors"
	"io"
	"math"
	"math/rand/v2"
	"testing"
	"testing/synctest"
	"time"

	"github.com/egoist/mygo/plugins/audiocapture"
	ma "github.com/intermernet/gominiaudio"
	"github.com/pion/webrtc/v4"
)

func TestMicrophoneStall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		frozen := &captureStream{pcm: audiocapture.NewRingBuffer(frameSize), ready: make(chan struct{}, 1), closed: make(chan struct{}), stop: func() {}}
		backend := audiocapture.NewFakeBackend(nil, func(audiocapture.StreamRequest) (audiocapture.Stream, error) { return stalledMic{frozen}, nil })
		track, err := webrtc.NewTrackLocalStaticSample(voiceCodec, "voice", "gomeet")
		if err != nil {
			t.Fatal(err)
		}
		mic, err := startMic(t.Context(), backend, "", track, new(gain), false)
		if err != nil {
			t.Fatal(err)
		}
		defer mic.close()
		// Deliver zero-valued PCM for longer than the stall threshold.
		for i := 0; i < 4; i++ {
			frozen.write(nil, nil, make([]byte, 4*frameSize), frameSize)
			synctest.Wait()
			time.Sleep(time.Second)
			select {
			case err := <-mic.done:
				t.Fatalf("digital silence stopped capture: %v", err)
			default:
			}
		}
		select {
		case err := <-mic.done:
			if !errors.Is(err, io.ErrNoProgress) {
				t.Fatalf("stall error %v", err)
			}
		case <-time.After(4 * time.Second):
			t.Fatal("stalled capture did not terminate")
		}
	})
}

type stalledMic struct{ *captureStream }

func (s stalledMic) Read(buf []float32) (int, error) {
	for {
		if n := s.pcm.Read(buf); n != 0 {
			return n, nil
		}
		select {
		case <-s.ready:
		case <-s.closed:
			return 0, io.EOF
		}
	}
}

func TestPlaybackRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := mixer{feeds: map[*speaker]*audiocapture.RingBuffer{new(speaker): audiocapture.NewRingBuffer(4 * frameSize)}}
		defer m.close()
		var attempts, closed int
		var playback ma.DeviceCallbacks
		m.open = func(kind ma.DeviceType, id string, cb ma.DeviceCallbacks) (func(), error) {
			if kind != ma.DeviceTypePlayback || id != "chosen" {
				t.Error("substituted output")
			}
			attempts++
			if attempts == 1 {
				return nil, audiocapture.ErrDeviceNotFound
			}
			playback = cb
			return func() { closed++ }, nil
		}
		cfg := Audio{Speaker: "chosen"}
		update := func() { m.update(cfg); synctest.Wait() }
		update()
		update()
		if !m.failed || !m.blocked {
			t.Fatal("device failure not detected")
		}
		for range 10 {
			update()
		}
		if attempts != 1 {
			t.Fatal("retried without waiting")
		}
		time.Sleep(time.Second)
		update()
		render := func() { playback.Data(nil, make([]byte, 4*480), nil, 480); update() }
		render()
		if attempts != 2 || m.failed || m.blocked {
			t.Fatal("output did not recover")
		}
		time.Sleep(4 * time.Second)
		update()
		if !m.failed || closed != 1 {
			t.Fatal("stalled output not released")
		}
		time.Sleep(time.Second)
		update()
		render()
		if attempts != 3 || m.failed {
			t.Fatal("stalled output not reopened")
		}
		cfg.Disabled = true
		update()
		time.Sleep(12 * time.Second)
		update()
		if attempts != 3 || closed != 2 {
			t.Fatal("device active while disabled")
		}
	})
}

func TestNoiseGainFlutter(t *testing.T) {
	rng := rand.New(rand.NewPCG(71, 81))
	for _, amplitude := range []float64{.002, .003, .004, .005, .006, .008, .01} {
		var reducer noiseReducer
		var prev, peak float64
		var transitions int
		for f := 0; f < 200; f++ {
			var frame [frameSize]float32
			for i := range frame {
				p := 2 * math.Pi * 180 * float64(f*frameSize+i) / sampleRate
				frame[i] = float32(amplitude*(math.Sin(p)+.55*math.Sin(3*p)+.2*math.Sin(6*p)) + .004*rng.NormFloat64())
			}
			reducer.apply(&frame)
			gain := float64(reducer.bands[6].gain)
			if f > 50 {
				delta := math.Abs(prev - gain)
				peak = max(peak, delta)
				if delta > .2 {
					transitions++
				}
			}
			prev = gain
		}
		t.Logf("amplitude %.4f: peak %.3f transitions %d", amplitude, peak, transitions)
		if transitions != 0 {
			t.Errorf("abrupt gain changes at a steady signal level")
		}
	}
}

// A burst of three device periods followed by one consumes exactly
// two Opus frames. A two-period FIFO would underrun in the first burst.
func TestPlaybackBurst(t *testing.T) {
	feed := audiocapture.NewRingBuffer(frameSize * 4)
	m := mixer{feeds: map[*speaker]*audiocapture.RingBuffer{new(speaker): feed}}
	var frame [frameSize]float32
	var out [4 * (frameSize / 2)]byte
	played := 0
	for i := range 8 {
		for j := range frame {
			frame[j] = float32(i*frameSize+j+1) / 8192
		}
		queuePlayback(feed, frame[:], i == 0)
		periods := 3 - 2*(i%2)
		for range periods {
			m.render(nil, out[:], nil, frameSize/2)
			for j := 0; j < len(out); j += 4 {
				played++
				want := float32(max(0, played-frameSize/2)) / 8192
				got := math.Float32frombits(binary.LittleEndian.Uint32(out[j:]))
				if got != want {
					t.Fatalf("sample %d got %f, want %f", played, got, want)
				}
			}
		}
	}
}

func TestPlaybackStuckOpen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		feed := audiocapture.NewRingBuffer(frameSize * 4)
		m := mixer{feeds: map[*speaker]*audiocapture.RingBuffer{new(speaker): feed}}
		defer m.close()
		ready := make(chan struct{})
		var attempts, closed int
		m.open = func(_ ma.DeviceType, _ string, cb ma.DeviceCallbacks) (func(), error) {
			attempts++
			<-ready
			data := []byte{1, 2, 3, 4}
			cb.Data(nil, data, nil, 1)
			if binary.LittleEndian.Uint32(data) != 0 {
				t.Error("late callback played audio after cancellation")
			}
			return func() { closed++ }, nil
		}
		m.update(Audio{})
		time.Sleep(4 * time.Second)
		m.update(Audio{})
		time.Sleep(10 * time.Second)
		m.update(Audio{})
		synctest.Wait()
		if attempts != 1 || !m.failed {
			t.Error("stalled open retried concurrently or went undetected")
		}
		m.update(Audio{Disabled: true})
		close(ready)
		synctest.Wait()
		if closed != 1 {
			t.Error("late device not closed")
		}
	})
}
