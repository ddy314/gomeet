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
