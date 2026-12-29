package meeting

import (
	"bytes"
	"io"
	"net"
	"os"
	"sync/atomic"
	"time"

	"github.com/ddy314/gomeet/internal/relay"
	"github.com/pion/transport/v5/deadline"
)

// Each Pion connection uses a virtual UDP link through the room server.
// Only ICE, DTLS and protected WebRTC media packets go on the wire. The
// documentation addresses distinguish the ends inside Pion; no OS socket
// ever sends to these addresses or to an address supplied by another member.
type roomLink struct {
	local, remote *net.UDPAddr
	incoming      linkQueue
	done          chan struct{}
	readDeadline  *deadline.Deadline
	send          func([]byte)
	closed        atomic.Bool
	lastAudio     []byte // only the room loop delivers inbound packets
	writeDeadline atomic.Int64
}

// The relay hands us immutable packet slices. Retain them until ReadFrom
// copies directly into Pion's buffer, preserving order within each queue.
type linkQueue struct {
	live, video chan []byte
}

func (q *linkQueue) Count() int { return len(q.live) + len(q.video) }

func newRoomLink(offerer bool, send func([]byte)) *roomLink {
	a := &net.UDPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 5000}
	b := &net.UDPAddr{IP: net.IPv4(192, 0, 2, 2), Port: 5000}
	if !offerer {
		a, b = b, a
	}
	const videoSlots = 128
	return &roomLink{
		local: a, remote: b, send: send,
		incoming: linkQueue{
			live:  make(chan []byte, videoSlots+datagramFrames+8),
			video: make(chan []byte, videoSlots),
		},
		done:         make(chan struct{}),
		readDeadline: deadline.New(),
	}
}

// One ICE agent and one component per link, so no ufrag demultiplexing.
func (l *roomLink) GetListenAddresses() []net.Addr { return []net.Addr{l.local} }

func (l *roomLink) GetConn(string, net.Addr) (net.PacketConn, error) { return l, nil }

func (l *roomLink) RemoveConnByUfrag(string) {}

func (l *roomLink) LocalAddr() net.Addr { return l.local }

// The room loop is the sole writer. Reserve space for an entire speech
// repair burst plus ICE and DTLS when video has reached its limit.
func (l *roomLink) writeIncoming(packet []byte) {
	if l.closed.Load() {
		return
	}
	q := l.incoming.live
	if len(packet) >= 12 && packet[0]>>6 == 2 && packet[1]&127 == videoPT {
		q = l.incoming.video
	}
	if l.incoming.Count() >= cap(q) {
		return
	}
	if audioRTP(packet) {
		if bytes.Equal(l.lastAudio, packet) {
			return
		}
		l.lastAudio = packet
	}
	q <- packet
}

func (l *roomLink) nextPacket() ([]byte, error) {
	timeout := l.readDeadline.Done()
	select {
	case <-timeout:
		return nil, os.ErrDeadlineExceeded
	default:
	}
	// Prefer queued speech and connection control over queued video.
	// Only wait on the deadline and close signals if both queues are empty.
	select {
	case p := <-l.incoming.live:
		return p, nil
	default:
	}
	select {
	case p := <-l.incoming.video:
		return p, nil
	default:
	}
	select {
	case p := <-l.incoming.live:
		return p, nil
	case p := <-l.incoming.video:
		return p, nil
	case <-l.done:
		return nil, io.EOF
	case <-timeout:
		return nil, os.ErrDeadlineExceeded
	}
}

func (l *roomLink) ReadFrom(buf []byte) (int, net.Addr, error) {
	packet, err := l.nextPacket()
	if err != nil {
		return 0, l.remote, err
	}
	n := copy(buf, packet)
	if n < len(packet) {
		return n, l.remote, io.ErrShortBuffer
	}
	return n, l.remote, nil
}

func (l *roomLink) WriteTo(buf []byte, dest net.Addr) (int, error) {
	if l.closed.Load() {
		return 0, net.ErrClosed
	}
	if d := l.writeDeadline.Load(); d != 0 && d <= time.Now().UnixNano() {
		return 0, os.ErrDeadlineExceeded
	}
	if addr, ok := dest.(*net.UDPAddr); !ok || addr.Port != l.remote.Port || !addr.IP.Equal(l.remote.IP) {
		return 0, net.InvalidAddrError("unexpected room endpoint")
	}
	if len(buf) > relay.MaxPacket {
		return 0, net.InvalidAddrError("room packet too large")
	}
	l.send(buf)
	return len(buf), nil
}

func (l *roomLink) SetReadDeadline(t time.Time) error {
	l.readDeadline.Set(t)
	return nil
}

func (l *roomLink) SetWriteDeadline(t time.Time) error {
	if t.IsZero() {
		l.writeDeadline.Store(0)
	} else {
		l.writeDeadline.Store(t.UnixNano())
	}
	return nil
}

func (l *roomLink) SetDeadline(t time.Time) error {
	_ = l.SetWriteDeadline(t)
	return l.SetReadDeadline(t)
}

func (l *roomLink) Close() error {
	if !l.closed.Swap(true) {
		close(l.done)
	}
	return nil
}
