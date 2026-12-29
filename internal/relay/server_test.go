package relay

import (
	"testing"

	"golang.org/x/time/rate"
)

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
