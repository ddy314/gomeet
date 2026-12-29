package meeting

import (
	"context"
	"encoding/binary"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/ddy314/gomeet/internal/relaytest"
	"github.com/egoist/mygo/plugins/audiocapture"
)

func TestAudioRouting(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := &client{Session: New(), cancel: cancel, states: make(chan State, 32), done: make(chan error, 1)}
	tone := audiocapture.NewToneBackend(450, .25, audiocapture.Format{SampleRate: sampleRate, Channels: 1}, 0, true)
	opened := make(chan string, 8)
	c.backend = audiocapture.NewFakeBackend(nil, func(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
		opened <- req.DeviceID
		if req.DeviceID == "missing" {
			return nil, audiocapture.ErrDeviceNotFound
		}
		return tone.Open(req)
	})
	config := Config{Server: relaytest.Start(t), Create: true, Name: "Alice", MicOn: true, Audio: Audio{Microphone: "internal"}}
	go func() { c.done <- c.Run(ctx, config, func(s State) { c.states <- s }) }()
	expect := func(id string) {
		t.Helper()
		select {
		case got := <-opened:
			if got != id {
				t.Fatalf("opened %q, want %q", got, id)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("never opened %q", id)
		}
	}
	c.wait(t, func(s State) bool { return !s.Self.Muted })
	expect("internal")
	c.SetAudio(Audio{Microphone: "internal", Speaker: "headphones"})
	c.SetAudio(Audio{Microphone: "usb", Speaker: "headphones"})
	expect("usb")
	c.SetAudio(Audio{Microphone: "missing"})
	c.wait(t, func(s State) bool { return s.Self.Muted && strings.Contains(s.Warning, "麦克风") })
	expect("missing")
	c.SetAudio(Audio{Microphone: "usb"})
	c.wait(t, func(s State) bool { return s.Self.Muted && s.Warning == "" })
	c.ToggleMic()
	expect("usb")
	c.wait(t, func(s State) bool { return !s.Self.Muted })
	c.SetAudio(Audio{Disabled: true})
	c.ToggleMic() // ignored while both devices are off
	c.SetAudio(Audio{Microphone: "internal"})
	c.wait(t, func(s State) bool { return s.Self.Muted })
	c.ToggleMic()
	expect("internal")
	c.wait(t, func(s State) bool { return !s.Self.Muted })
	c.stop(t)
	if len(opened) != 0 {
		t.Fatal("unexpected extra microphone open")
	}
}

func TestMixAndDisable(t *testing.T) {
	a, b := audiocapture.NewRingBuffer(64), audiocapture.NewRingBuffer(64)
	a.Write([]float32{.3, .7, -.8, .1})
	b.Write([]float32{.2, .8, -.8})
	closed := false
	m := mixer{feeds: map[*speaker]*audiocapture.RingBuffer{new(speaker): a, new(speaker): b}, stop: func() { closed = true }}
	var buf [20]byte
	m.render(nil, buf[:], nil, 5)
	for i, want := range []float32{.5, 1, -1, .1, 0} {
		got := math.Float32frombits(binary.LittleEndian.Uint32(buf[i*4:]))
		if got != want {
			t.Fatalf("sample %d got %f want %f", i, got, want)
		}
	}
	a.Write([]float32{.5})
	m.update(Audio{Disabled: true})
	if !closed || !m.blocked || a.Available() != 0 {
		t.Fatal("disabled audio retained queued samples or a device handle")
	}
}

func TestLevels(t *testing.T) {
	s := New()
	m := &s.mixer
	feed := audiocapture.NewRingBuffer(64)
	m.feeds = map[*speaker]*audiocapture.RingBuffer{new(speaker): feed}
	for _, tc := range []struct {
		in, out      int
		mic, speaker float32
	}{
		{100, 100, .25, .25}, {200, 50, .5, .125}, {0, 200, 0, .5}, {50, 0, .125, 0}, {-2, 350, 0, .5},
	} {
		s.SetLevels(Levels{Input: AtPercent(tc.in), Output: AtPercent(tc.out)})
		samples := []float32{.25, -.25, 1, -1, 0}
		s.input.apply(samples)
		if samples[0] != tc.mic || samples[1] != -tc.mic || samples[2] > 1 || samples[3] != -samples[2] || samples[4] != 0 {
			t.Fatal("input", tc, samples)
		}
		feed.Write([]float32{.25})
		var out [4]byte
		m.render(nil, out[:], nil, 1)
		if got := math.Float32frombits(binary.LittleEndian.Uint32(out[:])); got != tc.speaker {
			t.Fatal("output", tc, got)
		}
	}
}

func TestLevelChangeWithoutRestart(t *testing.T) {
	server := relaytest.Start(t)
	a := start(t, Config{Server: server, Create: true, Name: "A", MicOn: true}, 450, 900)
	first := a.wait(t, func(s State) bool { return !s.Self.Muted })
	b := start(t, Config{Server: server, Input: first.Invite.Code, Name: "B"}, 900, 450)
	b.waitAudio(t)
	a.SetLevels(Levels{Input: AtPercent(0)})
	time.Sleep(350 * time.Millisecond)
	before := b.heard.Load()
	time.Sleep(150 * time.Millisecond)
	if b.heard.Load() != before {
		t.Fatal("input still audible at zero level")
	}
	a.SetLevels(Levels{Input: AtPercent(150)})
	b.waitAudio(t)
	b.stop(t)
	a.stop(t)
}
