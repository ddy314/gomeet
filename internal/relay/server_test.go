package relay

import (
	"net"
	"testing"
	"time"

	"golang.org/x/time/rate"
)

func TestStopShareWithBackloggedVideo(t *testing.T) {
	s := &Server{access: "test", slots: make(chan struct{}, 1), rooms: make(map[string]map[string]*participant), admissions: rate.NewLimiter(10, 20)}
	host := &participant{Member: Member{ID: "a", Name: "A"}, out: make(chan Message, 16)}
	if status := s.enter(host, Message{Type: "create"}); status != 0 {
		t.Fatal(status)
	}
	server, client := net.Pipe()
	s.slots <- struct{}{}
	go s.handle(t.Context(), &Conn{tcp: server, stream: server})
	c := &Conn{tcp: client, stream: client}
	defer c.Close()
	if err := c.Send(Message{Type: "join", Code: host.code, Access: s.access, Member: Member{Name: "B"}}); err != nil {
		t.Fatal(err)
	}
	read := func() Message {
		t.Helper()
		m, err := c.Receive(2 * time.Second)
		if err != nil {
			t.Fatal("receiver disconnected during stop", err)
		}
		return m
	}
	welcome := read()
	if welcome.Type != "welcome" {
		t.Fatal(welcome.Type)
	}
	// Pause the reader while a video burst fills the receiver's queue.
	peer := welcome.Member.ID
	for range 180 {
		s.route(host, Message{Type: "media", To: peer, Packet: make([]byte, MaxPacket)})
	}
	stop := []byte(`{"video":{}}`)
	s.route(host, Message{Type: "signal", To: peer, Data: stop})
	s.route(host, Message{Type: "mute", Muted: false})
	m := read()
	for m.Type == "media" {
		m = read()
	}
	if m.Type != "signal" || string(m.Data) != string(stop) || m.From != host.ID {
		t.Fatal("lost stop signal", m)
	}
	if m = read(); m.Type != "mute" || m.Muted || m.From != host.ID {
		t.Fatal("lost microphone update", m)
	}
}

func TestRooms(t *testing.T) {
	s := &Server{rooms: make(map[string]map[string]*participant), admissions: rate.NewLimiter(10, 20)}
	join := func(id, code string) *participant {
		t.Helper()
		p := &participant{Member: Member{ID: id, Name: id}, out: make(chan Message, 16)}
		h := Message{Type: "join", Code: code}
		if code == "" {
			h.Type = "create"
		}
		if status := s.enter(p, h); status != 0 {
			t.Fatal(status)
		}
		m := <-p.out
		if m.Type != "welcome" || !ValidCode(m.Code) || m.Code != p.code {
			t.Fatal("invalid welcome")
		}
		return p
	}
	a := join("a", "")
	b := join("b", a.code)
	c := join("c", "")
	if c.code == a.code {
		t.Fatal("collision")
	}
	if m := <-a.out; m.Type != "join" || m.Member.ID != b.ID {
		t.Fatal("missing arrival")
	}
	// A client may neither address another room nor forge the sender.
	for _, target := range []*participant{a, b, c} {
		s.route(a, Message{Type: "media", From: c.ID, To: target.ID, Packet: []byte{1}})
	}
	if len(a.out) != 0 || len(c.out) != 0 || len(b.out) != 1 || (<-b.out).From != a.ID {
		t.Fatal("invalid recipient or sender")
	}
	if s.route(a, Message{Type: "media", To: b.ID, Packet: make([]byte, MaxPacket+1)}) || s.route(a, Message{Type: "join"}) {
		t.Fatal("accepted invalid event")
	}
	s.leave(a)
	if m := <-b.out; m.Type != "leave" || m.From != a.ID {
		t.Fatal("missing departure")
	}
	d := join("d", b.code)
	s.leave(b)
	s.leave(d)
	if len(s.rooms) != 1 || s.enter(&participant{Member: Member{Name: "gone"}}, Message{Type: "join", Code: a.code}) != 404 {
		t.Fatal("expired room survived")
	}
	s.leave(c)
	if len(s.rooms) != 0 {
		t.Fatal("room leaked")
	}
}
