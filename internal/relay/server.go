package relay

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"errors"
	"math/big"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/quic-go/quic-go"
	"golang.org/x/time/rate"
)

type Server struct {
	tcp        net.Listener
	udp        *quic.Listener
	access     string
	admissions *rate.Limiter
	slots      chan struct{}
	mu         sync.Mutex
	rooms      map[string]map[string]*participant
}

type participant struct {
	Member
	code string
	conn *Conn
	out  chan Message
}

const controlReserve = 2 * MaxMembers

func Listen(address string, cert tls.Certificate, access string) (*Server, error) {
	if len(access) < 32 {
		return nil, errors.New("missing private deployment access key")
	}
	config := &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13, NextProtos: []string{alpn}}
	tcp, err := tls.Listen("tcp4", address, config)
	if err != nil {
		return nil, err
	}
	udp, err := quic.ListenAddr(tcp.Addr().String(), config, quicSettings())
	if err != nil {
		tcp.Close()
		return nil, err
	}
	return &Server{tcp: tcp, udp: udp, access: access, admissions: rate.NewLimiter(6, 30), slots: make(chan struct{}, 128), rooms: make(map[string]map[string]*participant)}, nil
}
func (s *Server) Address() string { return s.tcp.Addr().String() }

func (s *Server) Serve(parent context.Context) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	defer s.tcp.Close()
	defer s.udp.Close()
	errs := make(chan error, 2)
	go func() {
		for {
			c, err := s.tcp.Accept()
			if err != nil {
				errs <- err
				return
			}
			select {
			case s.slots <- struct{}{}:
				go s.handle(ctx, &Conn{stream: c, tcp: c})
			default:
				c.Close()
			}
		}
	}()
	go func() {
		for {
			q, err := s.udp.Accept(ctx)
			if err != nil {
				errs <- err
				return
			}
			select {
			case s.slots <- struct{}{}:
				go func() {
					init, stop := context.WithTimeout(ctx, 5*time.Second)
					defer stop()
					st, err := q.AcceptStream(init)
					if err != nil {
						q.CloseWithError(0, "")
						<-s.slots
						return
					}
					s.handle(ctx, &Conn{stream: st, udp: q})
				}()
			default:
				q.CloseWithError(0, "")
			}
		}
	}()
	select {
	case <-ctx.Done():
		return nil
	case err := <-errs:
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
}

func (s *Server) handle(parent context.Context, c *Conn) {
	defer func() { c.Close(); <-s.slots }()
	hello, err := c.Receive(6 * time.Second)
	if err != nil || subtle.ConstantTimeCompare([]byte(hello.Access), []byte(s.access)) != 1 {
		return
	}
	p := &participant{Member: Member{ID: rand.Text(), Name: hello.Member.Name, Muted: true, TCP: c.TCP()}, conn: c, out: make(chan Message, 64+controlReserve)}
	if status := s.enter(p, hello); status != 0 {
		if c.Send(Message{Type: "error", Status: status}) == nil {
			_, _ = c.Receive(time.Second)
		}
		return
	}
	defer s.leave(p)
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	go func() {
		defer cancel()
		ticker := time.NewTicker(12 * time.Second)
		defer ticker.Stop()
		for {
			var m Message
			select {
			case <-ctx.Done():
				return
			case m = <-p.out:
			case <-ticker.C:
				m = Message{Type: "ping"}
			}
			if c.Send(m) != nil {
				return
			}
		}
	}()
	media := rate.NewLimiter(400, 240)
	events := rate.NewLimiter(12, 60)
	for m := range c.Events(ctx) {
		if m.Type == "media" {
			if !media.Allow() {
				continue
			}
		} else if !events.Allow() {
			return
		}
		if !s.route(p, m) {
			return
		}
	}
}

// The server owns both the code and member identity. A departed room has
// no persistent record. There is no list or lookup API for active codes.
func (s *Server) enter(p *participant, h Message) int {
	if !ValidName(p.Name) || !s.admissions.Allow() {
		return 429
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	code := h.Code
	switch h.Type {
	case "create":
		for {
			v, err := rand.Int(rand.Reader, big.NewInt(900000000))
			if err != nil {
				return 500
			}
			code = strconv.Itoa(100000000 + int(v.Int64()))
			if s.rooms[code] == nil {
				break
			}
		}
		s.rooms[code] = make(map[string]*participant)
	case "join":
		if !ValidCode(code) || s.rooms[code] == nil {
			return 404
		}
	default:
		return 400
	}
	room := s.rooms[code]
	if len(room) >= MaxMembers {
		return 429
	}
	p.code = code
	welcome := Message{Type: "welcome", Code: code, Member: p.Member}
	for _, other := range room {
		welcome.Peers = append(welcome.Peers, other.Member)
		other.send(Message{Type: "join", Member: p.Member})
	}
	p.send(welcome)
	room[p.ID] = p
	return 0
}

func (s *Server) leave(p *participant) {
	s.mu.Lock()
	defer s.mu.Unlock()
	room := s.rooms[p.code]
	delete(room, p.ID)
	if len(room) == 0 {
		delete(s.rooms, p.code)
	}
	for _, other := range room {
		other.send(Message{Type: "leave", From: p.ID})
	}
}

func (s *Server) route(p *participant, m Message) bool {
	if m.Type == "pong" {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	room := s.rooms[p.code]
	switch m.Type {
	case "mute":
		p.Muted = m.Muted
		for _, other := range room {
			if other != p {
				other.send(Message{Type: "mute", From: p.ID, Muted: p.Muted})
			}
		}
	case "media", "signal":
		if m.Type == "media" {
			if len(m.Packet) == 0 || len(m.Packet) > MaxPacket {
				return false
			}
			m = Message{Type: "media", From: p.ID, To: m.To, Packet: m.Packet}
		} else {
			if len(m.Data) == 0 || len(m.Data) > 16384 {
				return false
			}
			m = Message{Type: "signal", From: p.ID, To: m.To, Data: m.Data}
		}
		if other := room[m.To]; other != nil && other != p {
			m.To = ""
			other.send(m)
		}
	default:
		return false
	}
	return true
}

func (p *participant) send(m Message) {
	// Producers hold the room lock. Keep the FIFO order, but reserve space
	// for control events (e.g. stop sharing and mute) during video bursts.
	if m.Type == "media" && len(p.out) >= max(1, cap(p.out)-controlReserve) {
		return
	}
	select {
	case p.out <- m:
	default:
		if m.Type != "media" {
			go p.conn.Close()
		}
	}
}
