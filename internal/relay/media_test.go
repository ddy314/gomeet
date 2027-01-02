package relay

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/quic-go/quic-go"
)

func TestMediaFraming(t *testing.T) {
	for _, n := range []int{1, 740, OrderedMinimum, MaxPacket} {
		for _, tag := range []byte{toPeer, fromPeer} {
			m := addressed(tag, "ABC234", bytes.Repeat([]byte{0xff}, n))
			old, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			for _, v2 := range []bool{false, true} {
				frame, err := appendMedia(nil, m, v2)
				if err != nil {
					t.Fatal(err)
				}
				if !v2 && !bytes.Equal(frame, old) {
					t.Fatal("changed legacy encoding")
				}
				if v2 && len(frame) != n+8 {
					t.Fatal("invalid binary size")
				}
				got, err := decodeMessage(frame, v2)
				if err != nil || got.From != m.From || got.To != m.To || got.Type != m.Type || !bytes.Equal(got.Packet, m.Packet) {
					t.Fatal(n, tag, v2, err)
				}
				if v2 && &got.Packet[0] != &frame[8] {
					t.Fatal("copied binary payload")
				}
				if v2 {
					if _, err := decodeMessage(frame, false); err == nil {
						t.Fatal("accepted unnegotiated binary encoding")
					}
				}
			}
		}
	}
	for _, bad := range [][]byte{nil, {1}, {1, 0, 5}, {2, 1, 'A'}, {2, 2, 'B'}, {1, 1, '"', 1}, {3, 1, 'A', 1}, append([]byte{1, 1, 'X'}, make([]byte, MaxPacket+1)...)} {
		if _, err := decodeMessage(bad, true); err == nil {
			t.Fatal("accepted malformed media")
		}
	}
}

func TestLiveQueueDuringBacklog(t *testing.T) {
	p := &participant{out: make(chan Message, controlReserve+1), live: make(chan Message, 2)}
	for range 100 {
		p.send(Message{Type: "media", Packet: make([]byte, OrderedMinimum)})
	}
	for n := range 3 {
		p.send(Message{Type: "media", Packet: []byte{byte(n)}})
	}
	if len(p.out) != 1 || len(p.live) != 2 || (<-p.live).Packet[0] != 1 || (<-p.live).Packet[0] != 2 {
		t.Fatal("lost current speech behind video")
	}
}

// Exercise both ALPN versions in one room with fresh local credentials.
// Read the ordered tail directly, without a datagram reader to mask bugs.
func TestMixedRelay(t *testing.T) {
	id, err := NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	s, err := Listen("127.0.0.1:0", id.TLS(), id.Access)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.Serve(t.Context()) }()
	t.Cleanup(func() {
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	e := id.Client(s.Address())
	a, err := Dial(t.Context(), e)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if a.TCP() || !a.v2 {
		t.Fatal("missing binary QUIC")
	}
	read := func(c *Conn, kind string) Message {
		t.Helper()
		m, err := c.Receive(2 * time.Second)
		if err != nil || m.Type != kind {
			t.Fatalf("expected %s, got %s (%v)", kind, m.Type, err)
		}
		return m
	}
	send := func(c *Conn, m Message) {
		t.Helper()
		if err := c.Send(m); err != nil {
			t.Fatal(err)
		}
	}
	send(a, Message{Type: "create", Access: e.Access, Member: Member{Name: "A"}})
	host := read(a, "welcome")
	if stats := a.PathStats(); stats.Protocol != "QUIC" || stats.Sent == 0 {
		t.Fatal(stats)
	}
	for _, v2 := range []bool{false, true} {
		cfg, err := e.TLS()
		if err != nil {
			t.Fatal(err)
		}
		if !v2 {
			cfg.NextProtos = []string{alpn}
		}
		c, err := tls.Dial("tcp", e.Address, cfg)
		if err != nil {
			t.Fatal(err)
		}
		b := &Conn{stream: c, tcp: c, v2: c.ConnectionState().NegotiatedProtocol == binaryALPN}
		defer b.Close()
		if stats := b.PathStats(); stats != (PathStats{Protocol: "TCP"}) {
			t.Fatal(stats)
		}
		if b.v2 != v2 {
			t.Fatal("incorrect TLS negotiation")
		}
		send(b, Message{Type: "join", Code: host.Code, Access: e.Access, Member: Member{Name: "B"}})
		guest := read(b, "welcome")
		read(a, "join")
		for _, n := range []int{OrderedMinimum, MaxPacket, 200} {
			payload := bytes.Repeat([]byte{0xf9}, n)
			send(a, Message{Type: "media", To: guest.Member.ID, Packet: payload})
			if got := read(b, "media"); got.From != host.Member.ID || !bytes.Equal(got.Packet, payload) {
				t.Fatal("bad QUIC to TCP relay")
			}
			var got Message
			if n < OrderedMinimum {
				// Block the server's reliable writer behind a video record.
				// Voice must still cross the relay before we release it.
				s.mu.Lock()
				dst := s.rooms[host.Code][host.Member.ID]
				dst.conn.writeMu.Lock()
				dst.send(Message{Type: "media", From: guest.Member.ID, Packet: make([]byte, OrderedMinimum)})
				s.mu.Unlock()
				send(b, Message{Type: "media", To: host.Member.ID, Packet: payload})
				ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
				data, err := a.udp.ReceiveDatagram(ctx)
				cancel()
				dst.conn.writeMu.Unlock()
				if err != nil {
					t.Fatal(err)
				}
				read(a, "media") // drain the delayed video record
				got, err = decodeMessage(data, true)
				if err != nil {
					t.Fatal(err)
				}
			} else {
				send(b, Message{Type: "media", To: host.Member.ID, Packet: payload})
				got = read(a, "media")
			}
			if got.From != guest.Member.ID || !bytes.Equal(got.Packet, payload) {
				t.Fatal("bad TCP to QUIC relay")
			}
		}
		b.Close()
		read(a, "leave")
	}
}

func TestLegacyALPN(t *testing.T) {
	id, err := NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	q, err := quic.ListenAddr("127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{id.TLS()}, NextProtos: []string{alpn}}, quicSettings())
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	c, err := Dial(t.Context(), id.Client(q.Addr().String()))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if c.v2 || c.TCP() {
		t.Fatal("failed to negotiate legacy QUIC")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	peer, err := q.Accept(ctx)
	if err != nil {
		t.Fatal(err)
	}
	m := Message{Type: "media", To: "OLD", Packet: []byte("test")}
	if err := c.Send(m); err != nil {
		t.Fatal(err)
	}
	got, err := peer.ReceiveDatagram(ctx)
	want, _ := json.Marshal(m)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatal("legacy wire mismatch", err)
	}
}

type benchStream struct{ bytes.Buffer }

func (*benchStream) SetReadDeadline(time.Time) error  { return nil }
func (*benchStream) SetWriteDeadline(time.Time) error { return nil }

// Same in-memory ordered stream for all three cases. Include the original
// framing copies and JSON decode, exclude actual socket and TLS costs.
func BenchmarkMediaStream(b *testing.B) {
	for _, size := range []int{200, OrderedMinimum, MaxPacket} {
		m := Message{Type: "media", To: "ABCDEFGHIJKLMNOPQRSTUVWXYZ", Packet: make([]byte, size)}
		for _, mode := range []string{"original", "v1", "v2"} {
			b.Run(fmt.Sprintf("%d/%s", size, mode), func(b *testing.B) {
				st := new(benchStream)
				c := &Conn{stream: st, v2: mode == "v2"}
				b.ReportAllocs()
				var wire int
				for b.Loop() {
					if mode == "original" {
						body, err := json.Marshal(m)
						if err != nil {
							b.Fatal(err)
						}
						c.writeMu.Lock()
						_ = st.SetWriteDeadline(time.Now().Add(4 * time.Second))
						frame := make([]byte, len(body)+2)
						binary.BigEndian.PutUint16(frame, uint16(len(body)))
						copy(frame[2:], body)
						_, _ = st.Write(frame)
						c.writeMu.Unlock()
						wire = st.Len()
						_ = st.SetReadDeadline(time.Now().Add(time.Second))
						var header [2]byte
						_, _ = io.ReadFull(st, header[:])
						buf := make([]byte, binary.BigEndian.Uint16(header[:]))
						_, _ = io.ReadFull(st, buf)
						var got Message
						if err := json.Unmarshal(buf, &got); err != nil {
							b.Fatal(err)
						}
					} else {
						if err := c.Send(m); err != nil {
							b.Fatal(err)
						}
						wire = st.Len()
						if _, err := c.Receive(time.Second); err != nil {
							b.Fatal(err)
						}
					}
				}
				b.ReportMetric(float64(wire), "wire-B/op")
			})
		}
	}
}
