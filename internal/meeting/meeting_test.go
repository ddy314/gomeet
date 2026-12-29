package meeting

import (
	"context"
	"crypto/rand"
	"math"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/audiocapture"
	"github.com/pion/rtp"
)

func TestInvite(t *testing.T) {
	c := Config{Name: "小雨", Server: "https://example.org/", Input: "abcd-efgh-2345"}
	i, err := c.Resolve()
	if err != nil || i.URL() != "wss://example.org/v1/rooms/ABCDEFGH2345" || i.DisplayCode() != "ABCD-EFGH-2345" {
		t.Fatal(i, err)
	}
	c.Server = ""
	c.Input = i.URL()
	if full, err := c.Resolve(); err != nil || full != i {
		t.Fatal(full, err)
	}
	for _, bad := range []string{"abcd", "ABCDEFGH2345", "ws://example.org/v1/rooms/ABCDEFGH2345", "wss://u@host/v1/rooms/ABCDEFGH2345", "wss://host/v1/rooms/ABCDEFGH2345?a"} {
		c.Input = bad
		if _, err := c.Resolve(); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	for _, bad := range []string{" ", "a\nb", strings.Repeat("字", 25)} {
		if _, err := (Config{Name: bad, Create: true}).Resolve(); err == nil {
			t.Fatal("invalid name")
		}
	}
}

func TestReorderAndLoss(t *testing.T) {
	s := newSpeaker(t.Context(), &meter{}, false)
	for _, n := range []uint16{65535, 1, 0} {
		s.queue(&rtp.Packet{Header: rtp.Header{SequenceNumber: n}})
	}
	if len(s.buffer) != 3 {
		t.Fatal("lost reordered packets at wraparound")
	}
	buf := make([]float32, frameSize)
	s.playFrame(buf)
	if s.next != 0 || len(s.buffer) != 2 {
		t.Fatal("wrong next packet")
	}
	s.queue(&rtp.Packet{Header: rtp.Header{SequenceNumber: 65535}})
	if len(s.buffer) != 2 {
		t.Fatal("accepted stale packet")
	}
	s.playFrame(buf)
	s.playFrame(buf)
	if !s.deadline.IsZero() {
		t.Fatal("playback should wait for new speech")
	}
}

type client struct {
	*Session
	cancel context.CancelFunc
	states chan State
	done   chan error
	heard  atomic.Int64
}

func start(t *testing.T, config Config, hz, wantHz float64) *client {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	c := &client{Session: New(), cancel: cancel, states: make(chan State, 64), done: make(chan error, 1)}
	t.Cleanup(cancel)
	c.backend = audiocapture.NewToneBackend(hz, 0.25, audiocapture.Format{SampleRate: sampleRate, Channels: 1}, 0, true)
	c.play = func(ctx context.Context, s *speaker) {
		var pcm [frameSize]float32
		for {
			n, err := s.Read(pcm[:])
			if err != nil {
				return
			}
			// Check the remote test frequency, not just arrival of RTP.
			var re, im float64
			for i, v := range pcm[:n] {
				a := 2 * math.Pi * wantHz * float64(i) / sampleRate
				re += float64(v) * math.Cos(a)
				im += float64(v) * math.Sin(a)
			}
			if math.Hypot(re, im) > float64(n)*0.04 {
				c.heard.Add(1)
			}
		}
	}
	go func() {
		c.done <- c.Run(ctx, config, func(s State) {
			select {
			case c.states <- s:
			case <-ctx.Done():
			}
		})
	}()
	return c
}

func (c *client) wait(t *testing.T, ok func(State) bool) State {
	t.Helper()
	var last State
	timer := time.NewTimer(8 * time.Second)
	defer timer.Stop()
	for {
		select {
		case last = <-c.states:
			if ok(last) {
				return last
			}
		case err := <-c.done:
			t.Fatalf("unexpected disconnect: %v", err)
		case <-timer.C:
			t.Fatalf("state timeout: %+v", last)
		}
	}
}

func (c *client) stop(t *testing.T) {
	t.Helper()
	c.cancel()
	select {
	case <-c.done:
	case <-time.After(3 * time.Second):
		t.Fatal("session hung on exit")
	}
}

func (c *client) waitAudio(t *testing.T) {
	t.Helper()
	want := c.heard.Load() + 5
	deadline := time.Now().Add(4 * time.Second)
	for c.heard.Load() < want {
		if time.Now().After(deadline) {
			t.Fatalf("missing decoded tone: got %d frames, need %d", c.heard.Load(), want)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestCall(t *testing.T) {
	t.Run("LAN", func(t *testing.T) { call(t, "") })
	t.Run("Worker", func(t *testing.T) {
		server := os.Getenv("GOMEET_TEST_WORKER")
		if server == "" {
			t.Skip("start wrangler and set GOMEET_TEST_WORKER")
		}
		call(t, server)
	})
}

func call(t *testing.T, server string) {
	a := start(t, Config{Name: "小雨 + 1", Create: true, Server: server}, 450, 900)
	first := a.wait(t, func(s State) bool { return s.Self.Muted })
	cfg := Config{Name: "B", Input: first.Invite.URL(), MicOn: true}
	b := start(t, cfg, 900, 450)
	a.wait(t, func(s State) bool { return len(s.Others) == 1 && s.Others[0].Status == Connected && !s.Others[0].Muted })
	b.wait(t, func(s State) bool {
		return len(s.Others) == 1 && s.Others[0].Name == "小雨 + 1" && s.Others[0].Muted && s.Others[0].Status == Connected
	})
	a.waitAudio(t)
	if b.heard.Load() != 0 {
		t.Fatal("muted user transmitted")
	}
	a.ToggleMic()
	b.waitAudio(t)
	a.ToggleMic()
	b.wait(t, func(s State) bool { return s.Others[0].Muted })
	time.Sleep(250 * time.Millisecond)
	before := b.heard.Load()
	time.Sleep(150 * time.Millisecond)
	if b.heard.Load() != before {
		t.Fatal("audio continued while muted")
	}
	a.ToggleMic()
	b.waitAudio(t)
	c := start(t, Config{Name: "C", Input: first.Invite.URL()}, 600, 450)
	c.wait(t, func(s State) bool {
		return len(s.Others) == 2 && s.Others[0].Status == Connected && s.Others[1].Status == Connected
	})
	c.waitAudio(t)
	c.stop(t)
	b.stop(t)
	a.wait(t, func(s State) bool { return len(s.Others) == 0 })
	a.stop(t)
}

func TestRoomLimits(t *testing.T) {
	code := rand.Text()[:12]
	server, closeRoom, err := host(t.Context(), "127.0.0.1", code)
	if err != nil {
		t.Fatal(err)
	}
	defer closeRoom()
	for _, origin := range []string{server, os.Getenv("GOMEET_TEST_WORKER")} {
		if origin == "" {
			continue
		}
		invite := Invite{origin, code}
		c := Config{Name: "Test"}
		if _, _, err := dial(t.Context(), invite, c); err == nil {
			t.Fatal("joined empty room")
		}
		for i := range MaxMembers {
			c.Create = i == 0
			conn, msg, err := dial(t.Context(), invite, c)
			if err != nil {
				t.Fatalf("member %d of %d on %s: %v", i+1, MaxMembers, origin, err)
			}
			defer conn.CloseNow()
			if len(msg.Peers) != i {
				t.Fatal("roster", msg)
			}
			if i == 0 {
				if _, _, err := dial(t.Context(), invite, c); err == nil {
					t.Fatal("recreated live room")
				}
			}
		}
		if _, _, err := dial(t.Context(), invite, c); err == nil {
			t.Fatal("exceeded room limit")
		}
	}
}
