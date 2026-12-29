package meeting

import (
	"context"
	"errors"
	"net"
	"strings"
	"syscall"
	"time"

	"github.com/pion/transport/v5"
	"github.com/pion/transport/v5/stdnet"
	"github.com/pion/webrtc/v4"
)

const (
	System  = ""
	Direct4 = "v4"
	Direct6 = "v6"
	Dual    = "dual"
)

var publicSTUN = []string{"stun:stun.cloudflare.com:3478", "stun:stun.l.google.com:19302"}

type adapter struct {
	name             string
	v4index, v6index int
	dns              []string
}

type mediaNet struct {
	transport.Net
	adapter
	ctx context.Context
}

func (n *mediaNet) control(network, _ string, raw syscall.RawConn) error {
	var err error
	if e := raw.Control(func(fd uintptr) { err = n.bind(fd, network) }); e != nil {
		return e
	}
	return err
}

func (n *mediaNet) ListenUDP(network string, addr *net.UDPAddr) (transport.UDPConn, error) {
	lc := net.ListenConfig{Control: n.control}
	c, err := lc.ListenPacket(n.ctx, network, addr.String())
	if err != nil {
		return nil, err
	}
	return c.(*net.UDPConn), nil
}

// Resolve only the two built-in STUN names on the chosen adapter. Never
// change the resolver used by the room WebSocket or other applications.
func (n *mediaNet) stun4() []string {
	ctx, cancel := context.WithTimeout(n.ctx, 2300*time.Millisecond)
	defer cancel()
	out := make(chan string, len(publicSTUN))
	for _, url := range publicSTUN {
		go func() {
			host, port, _ := net.SplitHostPort(strings.TrimPrefix(url, "stun:"))
			for _, server := range n.dns {
				req, stop := context.WithTimeout(ctx, 1050*time.Millisecond)
				resolver := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
					d := net.Dialer{Control: n.control}
					return d.DialContext(ctx, network+"4", net.JoinHostPort(server, "53"))
				}}
				addrs, err := resolver.LookupIP(req, "ip4", host)
				stop()
				if err != nil {
					continue
				}
				for _, ip := range addrs {
					if realServer(ip) {
						out <- "stun:" + net.JoinHostPort(ip.String(), port)
						return
					}
				}
			}
			out <- ""
		}()
	}
	var urls []string
	for range publicSTUN {
		if url := <-out; url != "" {
			urls = append(urls, url)
		}
	}
	return urls
}

func realServer(ip net.IP) bool {
	v := ip.To4()
	return v != nil && ip.IsGlobalUnicast() && !ip.IsPrivate() && v[0] != 28 && !(v[0] == 198 && (v[1] == 18 || v[1] == 19))
}

func (n *mediaNet) canBind(network string) bool {
	var addr net.UDPAddr
	c, err := n.ListenUDP(network, &addr)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func networkSettings(ctx context.Context, local bool, mode string) (webrtc.SettingEngine, webrtc.Configuration, error) {
	var se webrtc.SettingEngine
	var rtc webrtc.Configuration
	if local {
		se.SetIncludeLoopbackCandidate(true)
		se.SetIPFilter(func(ip net.IP) bool { return ip.IsPrivate() || ip.IsLoopback() })
		return se, rtc, nil
	}
	if mode == System {
		rtc.ICEServers = []webrtc.ICEServer{{URLs: publicSTUN}}
		return se, rtc, nil
	}
	if mode != Dual && mode != Direct4 && mode != Direct6 {
		return se, rtc, errors.New("未知测试模式")
	}
	base, err := stdnet.NewNet()
	if err != nil {
		return se, rtc, err
	}
	for _, dev := range adapters() {
		iface, err := net.InterfaceByName(dev.name)
		if err != nil {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		var v4, v6 bool
		for _, a := range addrs {
			ip, _, _ := net.ParseCIDR(a.String())
			if !ip.IsGlobalUnicast() {
				continue
			}
			if ip.To4() != nil {
				v4 = mode != Direct6
			} else if !ip.IsPrivate() {
				v6 = mode != Direct4
			}
		}
		if !v4 && !v6 {
			continue
		}
		media := &mediaNet{base, dev, ctx}
		v4 = v4 && media.canBind("udp4")
		v6 = v6 && media.canBind("udp6")
		if !v4 && !v6 {
			return se, rtc, errors.New("无法绑定物理网卡，请检查权限或试系统默认")
		}
		var types []webrtc.NetworkType
		if v4 {
			if urls := media.stun4(); len(urls) > 0 {
				rtc.ICEServers = []webrtc.ICEServer{{URLs: urls}}
				types = append(types, webrtc.NetworkTypeUDP4)
			} else if !v6 {
				return se, rtc, errors.New("无法通过物理网卡解析 STUN 地址，可试 IPv6 或系统默认")
			}
		}
		if v6 {
			types = append(types, webrtc.NetworkTypeUDP6)
		}
		se.SetNetworkTypes(types)
		se.SetInterfaceFilter(func(name string) bool { return name == dev.name })
		se.SetIPFilter(func(ip net.IP) bool { return ip.IsGlobalUnicast() && (ip.To4() != nil || !ip.IsPrivate()) })
		se.SetNet(media)
		return se, rtc, nil
	}
	if mode == Direct6 {
		return se, rtc, errors.New("未找到具有公网 IPv6 地址的物理网卡，请试 IPv4")
	}
	return se, rtc, errors.New("未找到可用的有线或无线网卡，请试系统默认")
}

func (p *peer) path() string {
	if p.pc.ConnectionState() != webrtc.PeerConnectionStateConnected || p.pc.SCTP() == nil {
		return ""
	}
	if p.link != nil {
		return "Tailscale · TCP"
	}
	pair, err := p.pc.SCTP().Transport().ICETransport().GetSelectedCandidatePair()
	if err != nil || pair == nil || pair.Remote == nil {
		return ""
	}
	ip := net.ParseIP(pair.Remote.Address)
	if ip == nil {
		return ""
	}
	family := "IPv4"
	if ip.To4() == nil {
		family = "IPv6"
	}
	return family + " · " + strings.ToUpper(pair.Remote.Protocol.String())
}
