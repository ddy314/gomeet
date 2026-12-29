package meeting

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

const testNode = "100.100.23.41"

// Stand in for a friend's local mixed port and the host's FlClash inbound
// forward. Never make a connection off the test machine.
func mockFlClash(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				c.SetDeadline(time.Now().Add(12 * time.Second))
				b := make([]byte, 255)
				if _, err := io.ReadFull(c, b[:2]); err != nil || b[0] != 5 {
					return
				}
				if _, err := io.ReadFull(c, b[:b[1]]); err != nil {
					return
				}
				c.Write([]byte{5, 0})
				if _, err := io.ReadFull(c, b[:10]); err != nil || b[0] != 5 || b[1] != 1 || b[3] != 1 || net.IP(b[4:8]).String() != testNode || binary.BigEndian.Uint16(b[8:10]) != 47891 {
					return
				}
				fwd, e := net.Dial("tcp4", "127.0.0.1:"+TailPort)
				if e != nil {
					return
				}
				defer fwd.Close()
				c.Write([]byte{5, 0, 0, 1, 127, 0, 0, 1, 0, 0})
				go func() { io.Copy(fwd, c); fwd.Close() }()
				io.Copy(c, fwd)
			}()
		}
	}()
	_, p, _ := net.SplitHostPort(l.Addr().String())
	return p
}

func TestTailnetCall(t *testing.T) {
	port := mockFlClash(t)
	// Neither a Worker nor a usable physical adapter is required.
	hostConf := Config{Name: "Host", Create: true, Server: "https://unused.invalid", Route: "unused", Tail: TailOptions{Enabled: true, Address: testNode}}
	a := start(t, hostConf, 450, 900)
	first := a.wait(t, func(s State) bool { return s.Hosting && s.Self.Muted })
	if !first.Invite.Tailnet() {
		t.Fatal("wrong room type")
	}
	guest := Config{Name: "Guest", Input: first.Invite.URL(), MicOn: true, Route: "unused", Tail: TailOptions{ProxyPort: port}}
	parsed, err := guest.Resolve()
	if err != nil || parsed != first.Invite {
		t.Fatal("invite mismatch")
	}
	// A stale or tampered fingerprint must fail even over the correct proxy.
	bad := first.Invite
	bad.Server = tailScheme + testNode + "/" + strings.Repeat("A", 43)
	if conn, _, err := dial(t.Context(), bad, guest); err == nil {
		conn.CloseNow()
		t.Fatal("bad pin accepted")
	}
	b := start(t, guest, 900, 450)
	a.wait(t, func(s State) bool { return len(s.Others) == 1 && s.Others[0].Path == "Tailscale · TCP" })
	a.waitAudio(t)
	if b.heard.Load() != 0 {
		t.Fatal("audio from muted host")
	}
	a.ToggleMic()
	b.waitAudio(t)
	b.ToggleMic()
	a.wait(t, func(s State) bool { return len(s.Others) == 1 && s.Others[0].Muted })
	third := guest
	third.Name = "Third"
	third.MicOn = false
	c := start(t, third, 600, 450)
	c.wait(t, func(s State) bool {
		return len(s.Others) == 2 && s.Others[0].Status == Connected && s.Others[1].Status == Connected
	})
	c.waitAudio(t)
	c.stop(t)
	b.stop(t)
	a.wait(t, func(s State) bool { return len(s.Others) == 0 })
	a.stop(t)
	ln, e := net.Listen("tcp4", "127.0.0.1:"+TailPort)
	if e != nil {
		t.Fatal("port not released", e)
	}
	ln.Close()
}

func TestTailnetBoundaries(t *testing.T) {
	for _, host := range []string{"100.63.0.1", "100.128.0.1", "127.0.0.1", "192.168.1.10", "100.100.100.100", "example.org", "100.90.0.1:81", "100.80.0.1@host", "::1", ""} {
		cfg := Config{Name: "A", Create: true, Tail: TailOptions{Enabled: true, Address: host}}
		if _, err := cfg.Resolve(); err == nil {
			t.Fatal("accepted host", host)
		}
		cfg.Create = false
		cfg.Input = tailScheme + host + "/" + strings.Repeat("A", 43) + roomPath + "ABCDEFGH2345"
		if _, err := cfg.Resolve(); err == nil {
			t.Fatal("accepted invite", host)
		}
	}
	for _, p := range []string{"0", "-1", "12345@host", "65536", "999999999"} {
		if (TailOptions{ProxyPort: p}).Validate() == nil {
			t.Fatal("invalid port", p)
		}
	}
	if _, err := Server(tailScheme + testNode); err == nil {
		t.Fatal("accepted Tailscale as a Worker")
	}
	plain := &room{invite: Invite{Server: "wss://example.org"}, ctx: context.Background()}
	frame := message{Type: "tail-media", Packet: []byte{1, 2}}
	if plain.send(frame) == nil {
		t.Fatal("Worker accepted a media frame")
	}
	if (&lanRoom{}).route(&socket{}, frame) {
		t.Fatal("normal LAN accepted a media frame")
	}
	if _, _, e := tailTransport(Invite{Server: "wss://example.org"}, Config{}); e == nil {
		t.Fatal("Worker transport used for Tailscale")
	}
}
