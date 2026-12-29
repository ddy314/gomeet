package meeting

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// FlClash forwards the selected tailnet TCP port to the same port on loopback.
// The peer's proxy settings are local only and never come from an invitation.
const (
	TailPort   = "47891"
	tailScheme = "gomeet-ts://"
)

var tailPrefix = netip.MustParsePrefix("100.64.0.0/10")

type TailOptions struct {
	Enabled   bool   `json:"enabled,omitempty"`
	Address   string `json:"address,omitempty"`
	System    bool   `json:"system,omitempty"`
	ProxyPort string `json:"proxyPort,omitempty"`
}

func validTailIP(s string) bool {
	ip, e := netip.ParseAddr(s)
	return e == nil && ip.Is4() && tailPrefix.Contains(ip) && s != "100.100.100.100"
}

func (o TailOptions) Validate() error {
	if (o.Enabled || o.Address != "") && !validTailIP(o.Address) {
		return errors.New("请填写发起人设备的 Tailscale IPv4 地址（100.64 至 100.127 开头）")
	}
	if o.ProxyPort != "" {
		p, err := strconv.ParseUint(o.ProxyPort, 10, 16)
		if err != nil || p == 0 {
			return errors.New("FlClash 混合端口应为 1 至 65535 的数字")
		}
	}
	return nil
}

func (i Invite) Tailnet() bool { return strings.HasPrefix(i.Server, tailScheme) }

func parseTailServer(s string) (string, string, error) {
	host, pin, ok := strings.Cut(strings.TrimPrefix(s, tailScheme), "/")
	decoded, e := base64.RawURLEncoding.Strict().DecodeString(pin)
	if !strings.HasPrefix(s, tailScheme) || !ok || !validTailIP(host) || e != nil || len(decoded) != sha256.Size || len(pin) != 43 {
		return "", "", errors.New("Tailscale 邀请不完整，请重新复制完整邀请")
	}
	return host, pin, nil
}

func certID(raw []byte) string {
	sum := sha256.Sum256(raw)
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// A fresh certificate for each room. The invite pins the certificate so a
// wrong route or local proxy cannot silently substitute a different room.
func tailCertificate(ip string) (tls.Certificate, string, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	now := time.Now()
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: now.Add(-5 * time.Minute), NotAfter: now.Add(30 * 24 * time.Hour), IPAddresses: []net.IP{net.ParseIP(ip)}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, pub, priv)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv}, certID(der), nil
}

func hostTail(ctx context.Context, o TailOptions, code string) (string, func(), error) {
	cert, pin, err := tailCertificate(o.Address)
	if err != nil {
		return "", nil, err
	}
	addr := "127.0.0.1"
	if o.System {
		addr = o.Address
	}
	ln, err := tls.Listen("tcp4", net.JoinHostPort(addr, TailPort), &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13})
	if err != nil {
		return "", nil, errors.New("无法监听 Tailscale 端口 47891，请检查地址、接入方式和端口占用")
	}
	return tailScheme + o.Address + "/" + pin, serveRoom(ctx, ln, code, true), nil
}

func tailTransport(invite Invite, c Config) (string, *http.Transport, error) {
	ip, pin, err := parseTailServer(invite.Server)
	if err != nil {
		return "", nil, err
	}
	host := ip
	// The authenticated invitation pins the per-room leaf instead of relying
	// on a public CA. No HTTP request or room code is sent before validation.
	tr := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, InsecureSkipVerify: true, VerifyConnection: func(s tls.ConnectionState) error {
		if len(s.PeerCertificates) != 1 || certID(s.PeerCertificates[0].Raw) != pin {
			return errors.New("Tailscale 会议身份不匹配")
		}
		leaf := s.PeerCertificates[0]
		roots := x509.NewCertPool()
		roots.AddCert(leaf)
		_, err := leaf.Verify(x509.VerifyOptions{DNSName: ip, Roots: roots})
		return err
	}}}
	if !c.Tail.System {
		if c.Create {
			host = "127.0.0.1"
		} else {
			port := c.Tail.ProxyPort
			if port == "" {
				port = "7890"
			}
			tr.Proxy = http.ProxyURL(&url.URL{Scheme: "socks5", Host: net.JoinHostPort("127.0.0.1", port)})
		}
	}
	return "wss://" + net.JoinHostPort(host, TailPort) + roomPath + invite.Code, tr, nil
}
