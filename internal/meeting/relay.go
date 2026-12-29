package meeting

import (
	"net"
	"os"
	"sync/atomic"
	"time"

	"github.com/pion/transport/v5/packetio"
	"github.com/pion/webrtc/v4"
)

// Each relay is a single-peer virtual UDP link carried by the room WebSocket.
// Only ICE, DTLS and protected WebRTC media packets go on the wire. The
// documentation addresses distinguish the ends inside Pion; no OS socket
// ever sends to these addresses or to an address supplied by another member.
type relayLink struct {
	local, remote *net.UDPAddr
	incoming      *packetio.Buffer
	send          func([]byte)
	closed        atomic.Bool
	writeDeadline atomic.Int64
}

func newRelay(offerer bool, send func([]byte)) *relayLink {
	a := &net.UDPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 5000}
	b := &net.UDPAddr{IP: net.IPv4(192, 0, 2, 2), Port: 5000}
	if !offerer {
		a, b = b, a
	}
	buf := packetio.NewBuffer()
	buf.SetLimitCount(32)
	return &relayLink{local: a, remote: b, incoming: buf, send: send}
}

// One ICE agent and one component per link, so no ufrag demultiplexing.
func (l *relayLink) GetListenAddresses() []net.Addr { return []net.Addr{l.local} }

func (l *relayLink) GetConn(string, net.Addr) (net.PacketConn, error) { return l, nil }

func (l *relayLink) RemoveConnByUfrag(string) {}

func (l *relayLink) LocalAddr() net.Addr { return l.local }

func (l *relayLink) ReadFrom(buf []byte) (int, net.Addr, error) {
	n, _, err := l.incoming.Read(buf, nil)
	return n, l.remote, err
}

func (l *relayLink) WriteTo(buf []byte, dest net.Addr) (int, error) {
	if l.closed.Load() {
		return 0, net.ErrClosed
	}
	if d := l.writeDeadline.Load(); d != 0 && d <= time.Now().UnixNano() {
		return 0, os.ErrDeadlineExceeded
	}
	if addr, ok := dest.(*net.UDPAddr); !ok || addr.Port != l.remote.Port || !addr.IP.Equal(l.remote.IP) {
		return 0, net.InvalidAddrError("unexpected relay endpoint")
	}
	if len(buf) > maxRelayPacket {
		return 0, net.InvalidAddrError("relay packet too large")
	}
	l.send(buf)
	return len(buf), nil
}

func (l *relayLink) SetReadDeadline(t time.Time) error { return l.incoming.SetReadDeadline(t) }

func (l *relayLink) SetWriteDeadline(t time.Time) error {
	if t.IsZero() {
		l.writeDeadline.Store(0)
	} else {
		l.writeDeadline.Store(t.UnixNano())
	}
	return nil
}

func (l *relayLink) SetDeadline(t time.Time) error {
	_ = l.SetWriteDeadline(t)
	return l.SetReadDeadline(t)
}

func (l *relayLink) Close() error {
	l.closed.Store(true)
	return l.incoming.Close()
}

const (
	maxRelayPacket = 4096
	directTimeout  = 5 * time.Second
)

// Only the original offerer can replace a connection. The other end can
// request a switch, including after a one-sided network interruption.
func (r *room) checkConnections(now time.Time) error {
	for _, p := range r.peers {
		state := p.pc.ConnectionState()
		if state == webrtc.PeerConnectionStateConnected {
			p.lastConnected = now
		}
		if p.link != nil || !p.canRelay || p.requested {
			continue
		}
		failed := state == webrtc.PeerConnectionStateFailed || state == webrtc.PeerConnectionStateClosed
		if !failed && !r.preferRelay && !p.preferRelay && now.Sub(p.lastConnected) < directTimeout {
			continue
		}
		if p.offerer {
			if err := r.switchToRelay(p); err != nil {
				return err
			}
		} else {
			p.requested = true
			if err := r.send(toPeer(p.ID, signal{RequestRelay: true})); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *room) switchToRelay(p *peer) error {
	if p.link != nil {
		return nil
	}
	p.close()
	return r.openPeer(p.Member, p.offerer, true)
}
