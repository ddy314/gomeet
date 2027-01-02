// Package relay carries room events and encrypted Pion packets over one
// authenticated connection per client. It never dials participant addresses.
package relay

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/quic-go/quic-go"
)

const (
	MaxMembers = 6
	MaxPacket  = 4096
	maxMessage = 32768
	alpn       = "gomeet/1"
	binaryALPN = "gomeet/2"
)

type Member struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Muted bool   `json:"muted"`
	TCP   bool   `json:"tcp,omitempty"`
}

type Message struct {
	Type   string          `json:"type"`
	Code   string          `json:"code,omitempty"`
	Access string          `json:"access,omitempty"`
	Member Member          `json:"member,omitzero"`
	Peers  []Member        `json:"peers,omitempty"`
	From   string          `json:"from,omitempty"`
	To     string          `json:"to,omitempty"`
	Packet []byte          `json:"packet,omitempty"`
	Data   json.RawMessage `json:"data,omitempty"`
	Muted  bool            `json:"muted,omitempty"`
	Status int             `json:"status,omitempty"`
}

func ValidName(s string) bool {
	return strings.TrimSpace(s) != "" && utf8.RuneCountInString(s) <= 24 && utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) })
}

func ValidCode(s string) bool {
	if len(s) != 9 || s[0] == '0' {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// Endpoint belongs to the private client distribution, not an invitation.
type Endpoint struct {
	Address     string
	Certificate string // base64 DER of the deployment's self-signed certificate
	Access      string
}

func (e Endpoint) TLS() (*tls.Config, error) {
	if _, _, err := net.SplitHostPort(e.Address); err != nil || len(e.Access) < 32 {
		return nil, errors.New("客户端未配置会议服务")
	}
	der, err := base64.StdEncoding.DecodeString(e.Certificate)
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: pool, ServerName: "gomeet.invalid", NextProtos: []string{binaryALPN, alpn}}, nil
}

func quicSettings() *quic.Config {
	return &quic.Config{EnableDatagrams: true, MaxIncomingStreams: 1, MaxIncomingUniStreams: -1,
		HandshakeIdleTimeout: 5 * time.Second, MaxIdleTimeout: 25 * time.Second, KeepAlivePeriod: 8 * time.Second,
		MaxStreamReceiveWindow: 256 << 10, MaxConnectionReceiveWindow: 512 << 10}
}

type stream interface {
	io.ReadWriter
	SetWriteDeadline(time.Time) error
	SetReadDeadline(time.Time) error
}

type Conn struct {
	writeMu sync.Mutex // serialize the ordered stream independently of voice datagrams
	stream  stream
	udp     *quic.Conn
	tcp     net.Conn
	once    sync.Once
	v2      bool // negotiated once during TLS handshake
}

// Only fall back before sending the initial request. A slow welcome must
// never create a second meeting or join the same meeting twice.
func Dial(ctx context.Context, e Endpoint) (*Conn, error) {
	cfg, err := e.TLS()
	if err != nil {
		return nil, err
	}
	probe, cancel := context.WithTimeout(ctx, 1800*time.Millisecond)
	defer cancel()
	q, err := quic.DialAddr(probe, e.Address, cfg, quicSettings())
	if err == nil {
		st, openErr := q.OpenStreamSync(probe)
		if openErr == nil {
			return &Conn{stream: st, udp: q, v2: q.ConnectionState().TLS.NegotiatedProtocol == binaryALPN}, nil
		}
		q.CloseWithError(0, "")
	}
	d := tls.Dialer{Config: cfg}
	c, err := d.DialContext(ctx, "tcp", e.Address)
	if err != nil {
		return nil, err
	}
	return &Conn{stream: c, tcp: c, v2: c.(*tls.Conn).ConnectionState().NegotiatedProtocol == binaryALPN}, nil
}

// PathStats describes the entire local connection to the relay, including
// audio, control and retransmissions. TCP does not expose QUIC counters.
type PathStats struct {
	Protocol           string
	RTTMillis          int
	Window, Sent, Lost uint64
}

func (c *Conn) PathStats() PathStats {
	if c == nil {
		return PathStats{}
	}
	if c.udp == nil {
		return PathStats{Protocol: "TCP"}
	}
	s := c.udp.ConnectionStats()
	p := PathStats{Protocol: "QUIC", Window: s.CongestionWindow, Sent: s.PacketsSent, Lost: s.PacketsLost}
	if s.SmoothedRTT > 0 {
		p.RTTMillis = max(1, int(s.SmoothedRTT.Round(time.Millisecond).Milliseconds()))
	}
	return p
}

func (c *Conn) TCP() bool { return c.tcp != nil }

func (c *Conn) Close() {
	c.once.Do(func() {
		if c.udp != nil {
			c.udp.CloseWithError(0, "")
		} else {
			c.tcp.Close()
		}
	})
}

// Small protected media packets go in QUIC
// datagrams, never waiting on retransmission of earlier voice. Large DTLS
// handshake flights, control messages and TCP fallback share a framed stream.
func (c *Conn) Send(m Message) error {
	var frame []byte
	if m.Type == "media" {
		buf := mediaFrames.Get().(*mediaFrame)
		defer mediaFrames.Put(buf)
		var err error
		frame, err = appendMedia(buf[:2], m, c.v2)
		if err != nil {
			return err
		}
		if c.udp != nil && len(m.Packet) < OrderedMinimum && len(frame)-2 <= maxDatagram {
			return c.udp.SendDatagram(frame[2:])
		}
	} else {
		b, err := json.Marshal(m)
		if err != nil {
			return err
		}
		if len(b) > maxMessage {
			return errors.New("message too large")
		}
		frame = append([]byte{0, 0}, b...)
	}
	binary.BigEndian.PutUint16(frame, uint16(len(frame)-2))
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if err := c.stream.SetWriteDeadline(time.Now().Add(4 * time.Second)); err != nil {
		return err
	}
	n, err := c.stream.Write(frame)
	if n != len(frame) && err == nil {
		return io.ErrShortWrite
	}
	return err
}

func (c *Conn) Receive(timeout time.Duration) (Message, error) {
	var m Message
	if err := c.stream.SetReadDeadline(time.Now().Add(timeout)); err != nil {
		return m, err
	}
	var size [2]byte
	if _, err := io.ReadFull(c.stream, size[:]); err != nil {
		return m, err
	}
	n := int(binary.BigEndian.Uint16(size[:]))
	if n == 0 || n > maxMessage {
		return m, errors.New("invalid frame")
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(c.stream, b); err != nil {
		return m, err
	}
	return decodeMessage(b, c.v2)
}

// Closing the stream is authoritative. QUIC already buffers the stream
// and datagrams independently. Keep their shared FIFO short, with one
// producer per path, so a video burst cannot fill every slot and cause
// the next speech datagram to be dropped. TCP has only one ordered path.
func (c *Conn) Events(ctx context.Context) <-chan Message {
	depth := 64
	if c.udp != nil {
		depth = 4
	}
	out := make(chan Message, depth)
	go func() {
		child, cancel := context.WithCancel(ctx)
		defer close(out)
		defer c.Close()
		done := make(chan struct{})
		go func() {
			defer close(done)
			if c.udp == nil {
				return
			}
			for {
				b, err := c.udp.ReceiveDatagram(child)
				if err != nil {
					return
				}
				if len(b) > maxDatagram {
					continue
				}
				m, err := decodeMessage(b, c.v2)
				if err != nil || m.Type != "media" || len(m.Packet) >= OrderedMinimum {
					continue
				}
				select {
				case out <- m:
				case <-child.Done():
					return
				}
			}
		}()
		defer func() { cancel(); <-done }()
		stop := context.AfterFunc(ctx, c.Close)
		defer stop()
		for {
			m, err := c.Receive(40 * time.Second)
			if err != nil {
				return
			}
			select {
			case out <- m:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out
}
