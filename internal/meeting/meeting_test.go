package meeting

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ddy314/gomeet/internal/relay"
	"github.com/ddy314/gomeet/internal/relaytest"
	"github.com/egoist/mygo/plugins/audiocapture"
	"github.com/pion/rtp"
)

func TestInvite(t *testing.T) {
	for _, input := range []string{"123456789", "123 456 789", " 123-456-789\n", "123　456　789"} {
		i, err := (Config{Name: "测试", Input: input}).Resolve()
		if err != nil || i.Code != "123456789" || i.DisplayCode() != "123 456 789" {
			t.Fatal(i, err)
		}
	}
	for _, input := range []string{"", "12345", "000000000", "1234567890", "ABCDEFGH2345", "https://example.org/v1/rooms/123456789", "12345678a"} {
		if _, err := (Config{Name: "测试", Input: input}).Resolve(); err == nil {
			t.Fatal("accepted", input)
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

// Retain the test carrier and add a changing harmonic envelope. A steady
// single-frequency oscillator is a noise source to the speech model.
type voicedTone struct {
	audiocapture.Stream
	hz     float64
	offset int
}

func (s *voicedTone) Read(dst []float32) (int, error) {
	n, err := s.Stream.Read(dst)
	for i := range dst[:n] {
		phase := 2 * math.Pi * float64(s.offset+i) / sampleRate
		p := phase * s.hz / 3
		dst[i] = float32((1 + .28*math.Sin(4*phase)) * (float64(dst[i]) + .15*math.Sin(p) + .08*math.Sin(2*p) + .05*math.Sin(7*p)))
	}
	s.offset += n
	return n, err
}

func start(t *testing.T, config Config, hz, wantHz float64, setup ...func(*Session)) *client {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	c := &client{Session: New(), cancel: cancel, states: make(chan State, 64), done: make(chan error, 1)}
	t.Cleanup(cancel)
	source := audiocapture.NewToneBackend(hz, 0.25, audiocapture.Format{SampleRate: sampleRate, Channels: 1}, 0, true)
	c.backend = audiocapture.NewFakeBackend(nil, func(req audiocapture.StreamRequest) (audiocapture.Stream, error) {
		stream, err := source.Open(req)
		if err != nil {
			return nil, err
		}
		return &voicedTone{Stream: stream, hz: hz}, nil
	})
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
	for _, f := range setup {
		f(c.Session)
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
	call(t, relaytest.Start(t), false)
}

func liveEndpoint(t *testing.T) relay.Endpoint {
	t.Helper()
	path := os.Getenv("GOMEET_LIVE_PROFILE")
	if path == "" {
		t.Skip("set GOMEET_LIVE_PROFILE to test a private deployment")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var server relay.Endpoint
	if err = json.Unmarshal(data, &server); err != nil {
		t.Fatal(err)
	}
	return server
}

func TestLiveCall(t *testing.T) {
	server := liveEndpoint(t)
	call(t, server, false)
	call(t, server, true)
}

func TestLiveAudio(t *testing.T) {
	server := liveEndpoint(t)
	a := start(t, Config{Create: true, Name: "Test A", MicOn: true, Server: server}, 450, 900)
	first := a.wait(t, func(s State) bool { return !s.Self.Muted })
	b := start(t, Config{Name: "Test B", MicOn: true, Server: server, Input: first.Invite.Code}, 900, 450)
	a.waitAudio(t)
	b.waitAudio(t)
	beforeA, beforeB := a.heard.Load(), b.heard.Load()
	const duration = 16 * time.Second
	time.Sleep(duration)
	receivedA, receivedB := a.heard.Load()-beforeA, b.heard.Load()-beforeB
	t.Logf("matches at the two decoders over %v: %d and %d, target %d", duration, receivedA, receivedB, duration/frameTime)
	if min(receivedA, receivedB) < int64(duration/frameTime)*9/10 {
		t.Error("frequent interruptions")
	}
	a.stop(t)
	b.wait(t, func(s State) bool { return len(s.Others) == 0 })
	b.stop(t)
}

// Stay muted past the read deadline. A room with no voice still needs
// periodic control traffic on both transports.
func TestLiveIdle(t *testing.T) {
	server := liveEndpoint(t)
	a := start(t, Config{Server: server, Create: true, Name: "A"}, 450, 900)
	first := a.wait(t, func(s State) bool { return s.Self.Muted })
	b := start(t, Config{Server: tcpOnly(t, server), Name: "B", Input: first.Invite.Code}, 900, 450)
	a.wait(t, func(s State) bool { return len(s.Others) == 1 && s.Others[0].Status == Connected })
	time.Sleep(43 * time.Second)
	a.ToggleMic()
	b.ToggleMic()
	b.waitAudio(t)
	a.waitAudio(t)
	b.stop(t)
	a.wait(t, func(s State) bool { return len(s.Others) == 0 })
	a.stop(t)
	time.Sleep(time.Second)
	conn, _, err := dial(t.Context(), first.Invite, Config{Server: server, Name: "C"})
	if err == nil {
		conn.Close()
		t.Fatal("joined a closed meeting")
	}
	if !strings.Contains(err.Error(), "不存在") {
		t.Fatal(err)
	}
}

// A TCP-only forwarder simulates networks where UDP cannot reach the relay.
func tcpOnly(t *testing.T, endpoint relay.Endpoint) relay.Endpoint {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	target := endpoint.Address
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				upstream, err := net.DialTimeout("tcp4", target, 4*time.Second)
				if err != nil {
					return
				}
				defer upstream.Close()
				go func() { io.Copy(c, upstream); c.Close() }()
				io.Copy(upstream, c)
			}()
		}
	}()
	endpoint.Address = l.Addr().String()
	return endpoint
}

func TestMixedTransports(t *testing.T) {
	call(t, relaytest.Start(t), true)
}

func call(t *testing.T, server relay.Endpoint, forceTCP bool) {
	a := start(t, Config{Name: "小雨 + 1", Create: true, Server: server}, 450, 900)
	first := a.wait(t, func(s State) bool { return s.Self.Muted })
	if !relay.ValidCode(first.Invite.Code) {
		t.Fatal("missing meeting number")
	}
	guest := server
	if forceTCP {
		guest = tcpOnly(t, server)
	}
	cfg := Config{Name: "B", Server: guest, Input: first.Invite.DisplayCode(), MicOn: true}
	b := start(t, cfg, 900, 450)
	both := a.wait(t, func(s State) bool { return len(s.Others) == 1 && s.Others[0].Status == Connected && !s.Others[0].Muted })
	t.Logf("connected (TCP fallback: creator=%t guest=%t)", first.Self.TCP, both.Others[0].TCP)
	if forceTCP && !both.Others[0].TCP {
		t.Fatal("missing TCP fallback")
	}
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
	c := start(t, Config{Name: "C", Server: server, Input: first.Invite.Code}, 600, 450)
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
	server := relaytest.Start(t)
	cfg := Config{Server: server, Name: "test"}
	bad := cfg
	bad.Server.Access = strings.Repeat("x", 40)
	bad.Create = true
	if c, _, err := dial(t.Context(), Invite{}, bad); err == nil {
		c.Close()
		t.Fatal("accepted unknown client")
	}
	bad.Server = relaytest.Start(t)
	bad.Server.Address = server.Address
	if c, _, err := dial(t.Context(), Invite{}, bad); err == nil {
		c.Close()
		t.Fatal("accepted untrusted server")
	}
	invite := Invite{Code: "123456789"}
	if _, _, err := dial(t.Context(), invite, cfg); err == nil {
		t.Fatal("joined empty room")
	}
	for i := range MaxMembers {
		cfg.Create = i == 0
		conn, welcome, err := dial(t.Context(), invite, cfg)
		if err != nil {
			t.Fatal(i, err)
		}
		defer conn.Close()
		invite.Code = welcome.Code
		if len(welcome.Peers) != i {
			t.Fatal("roster size", len(welcome.Peers))
		}
	}
	if _, _, err := dial(t.Context(), invite, cfg); err == nil {
		t.Fatal("exceeded room limit")
	}
}
