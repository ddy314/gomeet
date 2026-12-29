package meeting

import (
	"net"
	"os"
	"sync/atomic"
	"time"

	"github.com/pion/transport/v5/packetio"
)

// Each Tailscale call uses a single-peer virtual UDP link carried by the room WebSocket.
// Only ICE, DTLS and protected WebRTC media packets go on the wire. The
// documentation addresses distinguish the ends inside Pion; no OS socket
// ever sends to these addresses or to an address supplied by another member.
type tailLink struct {
	local, remote *net.UDPAddr
	incoming      *packetio.Buffer
	send          func([]byte)
	closed        atomic.Bool
	writeDeadline atomic.Int64
}

func newTailLink(offerer bool, send func([]byte)) *tailLink {
	a := &net.UDPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 5000}
	b := &net.UDPAddr{IP: net.IPv4(192, 0, 2, 2), Port: 5000}
	if !offerer {
		a, b = b, a
	}
	buf := packetio.NewBuffer()
	buf.SetLimitCount(32)
	return &tailLink{local: a, remote: b, incoming: buf, send: send}
}

// One ICE agent and one component per link, so no ufrag demultiplexing.
func (l *tailLink) GetListenAddresses() []net.Addr { return []net.Addr{l.local} }

func (l *tailLink) GetConn(string, net.Addr) (net.PacketConn, error) { return l, nil }

func (l *tailLink) RemoveConnByUfrag(string) {}

func (l *tailLink) LocalAddr() net.Addr { return l.local }

func (l *tailLink) ReadFrom(buf []byte) (int, net.Addr, error) {
	n, _, err := l.incoming.Read(buf, nil)
	return n, l.remote, err
}

func (l *tailLink) WriteTo(buf []byte, dest net.Addr) (int, error) {
	if l.closed.Load() {
		return 0, net.ErrClosed
	}
	if d := l.writeDeadline.Load(); d != 0 && d <= time.Now().UnixNano() {
		return 0, os.ErrDeadlineExceeded
	}
	if addr, ok := dest.(*net.UDPAddr); !ok || addr.Port != l.remote.Port || !addr.IP.Equal(l.remote.IP) {
		return 0, net.InvalidAddrError("unexpected tailnet endpoint")
	}
	if len(buf) > maxTailPacket {
		return 0, net.InvalidAddrError("tailnet packet too large")
	}
	l.send(buf)
	return len(buf), nil
}

func (l *tailLink) SetReadDeadline(t time.Time) error { return l.incoming.SetReadDeadline(t) }

func (l *tailLink) SetWriteDeadline(t time.Time) error {
	if t.IsZero() {
		l.writeDeadline.Store(0)
	} else {
		l.writeDeadline.Store(t.UnixNano())
	}
	return nil
}

func (l *tailLink) SetDeadline(t time.Time) error {
	_ = l.SetWriteDeadline(t)
	return l.SetReadDeadline(t)
}

func (l *tailLink) Close() error {
	l.closed.Store(true)
	return l.incoming.Close()
}

const maxTailPacket = 4096
