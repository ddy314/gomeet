package meeting

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/google/uuid"
)

// The built-in server lives only as long as its creator's session. It speaks
// the same WebSocket protocol as the Worker, scoped to one random room.
type lanRoom struct {
	ctx     context.Context
	path    string
	tail    bool
	mu      sync.Mutex
	members map[string]*socket
}

type socket struct {
	Member
	conn *websocket.Conn
	out  chan message
}

func host(ctx context.Context, addr, code string) (string, func(), error) {
	ln, err := net.Listen("tcp4", net.JoinHostPort(addr, "0"))
	if err != nil {
		return "", nil, err
	}
	return "ws://" + ln.Addr().String(), serveRoom(ctx, ln, code, false), nil
}

func serveRoom(ctx context.Context, ln net.Listener, code string, tail bool) func() {
	ctx, cancel := context.WithCancel(ctx)
	room := &lanRoom{ctx: ctx, tail: tail, path: roomPath + code, members: make(map[string]*socket)}
	server := &http.Server{Handler: room, ReadHeaderTimeout: 5 * time.Second, MaxHeaderBytes: 8192}
	go server.Serve(ln)
	return func() { cancel(); server.Close() }
}

func (r *lanRoom) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.URL.Path != r.path || req.Header.Get("Origin") != "" {
		w.WriteHeader(404)
		return
	}
	name, err := url.QueryUnescape(req.Header.Get("X-GoMeet-Name"))
	mode := req.Header.Get("X-GoMeet-Mode")
	if err != nil || !validName(name) || (mode != "create" && mode != "join") {
		w.WriteHeader(400)
		return
	}
	conn, err := websocket.Accept(w, req, nil)
	if err != nil {
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(32768)
	s := &socket{Member: Member{ID: uuid.NewString(), Name: name, Muted: true}, conn: conn, out: make(chan message, 64)}
	if status := r.enter(s, mode); status != 0 {
		write(r.ctx, conn, message{Type: "error", Status: status})
		return
	}
	defer r.leave(s)
	ctx, cancel := context.WithCancel(r.ctx)
	defer cancel()
	go func() {
		defer cancel()
		for {
			select {
			case <-ctx.Done():
				return
			case msg := <-s.out:
				if write(ctx, conn, msg) != nil {
					return
				}
			}
		}
	}()
	for {
		var msg message
		if wsjson.Read(ctx, conn, &msg) != nil {
			return
		}
		if !r.route(s, msg) {
			return
		}
	}
}

func (r *lanRoom) enter(s *socket, mode string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case mode == "join" && len(r.members) == 0:
		return 404
	case mode == "create" && len(r.members) != 0:
		return 409
	case len(r.members) >= MaxMembers:
		return 429
	default:
		welcome := message{Type: "welcome", Member: s.Member}
		for _, other := range r.members {
			welcome.Peers = append(welcome.Peers, other.Member)
			other.send(message{Type: "join", Member: s.Member})
		}
		s.send(welcome)
		r.members[s.ID] = s
		return 0
	}
}

func (r *lanRoom) leave(s *socket) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.members, s.ID)
	for _, other := range r.members {
		other.send(message{Type: "leave", From: s.ID})
	}
}

func (r *lanRoom) route(s *socket, msg message) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch msg.Type {
	case "mute":
		s.Muted = msg.Muted
		for _, other := range r.members {
			if other != s {
				other.send(message{Type: "mute", From: s.ID, Muted: s.Muted})
			}
		}
	case "tail-media":
		if !r.tail || len(msg.Packet) == 0 || len(msg.Packet) > maxTailPacket {
			return false
		}
		if other := r.members[msg.To]; other != nil && other != s {
			select {
			case other.out <- message{Type: "tail-media", From: s.ID, Packet: msg.Packet}:
			default:
			}
		}
	case "signal":
		if other := r.members[msg.To]; other != nil && other != s && json.Valid(msg.Data) {
			other.send(message{Type: "signal", From: s.ID, Data: msg.Data})
		}
	default:
		return false
	}
	return true
}

func (s *socket) send(msg message) {
	select {
	case s.out <- msg:
	default:
		go s.conn.CloseNow()
	}
}
