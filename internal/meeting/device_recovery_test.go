package meeting

import (
	"encoding/binary"
	"errors"
	"io"
	"math"
	"testing"
	"testing/synctest"
	"time"

	"github.com/egoist/mygo/plugins/audiocapture"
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
		mic, err := startMic(t.Context(), backend, Audio{}, track, new(gain), nil)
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
		var playback func([]byte)
		lost := make(chan struct{}, 1)
		m.playOutput = func(id string, quit <-chan struct{}, write func([]byte)) error {
			if id != "chosen" {
				t.Error("substituted output")
			}
			attempts++
			if attempts == 1 {
				return audiocapture.ErrDeviceNotFound
			}
			playback = write
			defer func() { closed++ }()
			select {
			case <-lost:
				return errors.New("lost render buffer")
			case <-quit:
				return nil
			}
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
		render := func() { playback(make([]byte, 4*480)); update() }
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
		// A render error after successful playback should wake the mixer
		// immediately, without waiting for the stall timeout.
		lost <- struct{}{}
		synctest.Wait()
		update()
		if !m.failed || !m.blocked || closed != 2 {
			t.Fatal("lost output not detected")
		}
		time.Sleep(time.Second)
		update()
		render()
		if attempts != 4 || m.failed || m.blocked {
			t.Fatal("lost output not reopened")
		}
		cfg.Disabled = true
		update()
		time.Sleep(12 * time.Second)
		update()
		if attempts != 4 || closed != 3 {
			t.Fatal("device active while disabled")
		}
	})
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
			m.render(out[:])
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
		m.playOutput = func(_ string, quit <-chan struct{}, write func([]byte)) error {
			attempts++
			<-ready
			data := []byte{1, 2, 3, 4}
			write(data)
			if binary.LittleEndian.Uint32(data) != 0 {
				t.Error("late callback played audio after cancellation")
			}
			<-quit
			closed++
			return nil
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
