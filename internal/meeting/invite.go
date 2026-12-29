package meeting

import (
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	roomPath   = "/v1/rooms/"
	MaxMembers = 6
)

var validCode = regexp.MustCompile("^[A-Z2-7]{12}$")

type Config struct {
	Name, Server, Input string
	Route               string
	Tail                TailOptions
	Create, MicOn       bool
	Audio               Audio
}

type Invite struct {
	Server, Code string
}

func (i Invite) URL() string { return i.Server + roomPath + i.Code }
func (i Invite) DisplayCode() string {
	if len(i.Code) != 12 {
		return ""
	}
	return i.Code[:4] + "-" + i.Code[4:8] + "-" + i.Code[8:]
}
func (i Invite) Local() bool { return strings.HasPrefix(i.Server, "ws://") }

func validName(name string) bool {
	if name == "" || utf8.RuneCountInString(name) > 24 || !utf8.ValidString(name) {
		return false
	}
	return !strings.ContainsFunc(name, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) })
}

// Server accepts a Worker origin, or a numeric private address for LAN/dev.
func Server(raw string) (string, error) {
	raw = strings.TrimSuffix(strings.TrimSpace(raw), "/")
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Path != "" || strings.ContainsAny(raw, "?#\\") {
		return "", errors.New("请输入有效的 Workers 地址，如 https://meet.example.com")
	}
	switch u.Scheme {
	case "wss", "https":
		return "wss://" + u.Host, nil
	case "ws", "http":
		ip := net.ParseIP(u.Hostname())
		if ip.IsPrivate() || ip.IsLoopback() || u.Hostname() == "localhost" {
			return "ws://" + u.Host, nil
		}
	}
	return "", errors.New("公网信令地址需要使用 https 或 wss")
}

// Resolve accepts a full invitation without changing the saved server.
func (c Config) Resolve() (Invite, error) {
	if !validName(strings.TrimSpace(c.Name)) {
		return Invite{}, errors.New("请输入 1 至 24 个字符的昵称")
	}
	if c.Create {
		if c.Tail.Enabled {
			if err := c.Tail.Validate(); err != nil {
				return Invite{}, err
			}
			return Invite{Code: rand.Text()[:12]}, nil
		}
		server, err := Server(c.Server)
		return Invite{server, rand.Text()[:12]}, err
	}
	input := strings.TrimSpace(c.Input)
	origin, code, full := strings.Cut(input, roomPath)
	if !full {
		if c.Tail.Enabled {
			return Invite{}, errors.New("Tailscale 会议请粘贴完整邀请")
		}
		origin, code = c.Server, input
	}
	code = strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(code))
	if !validCode.MatchString(code) {
		return Invite{}, errors.New("请粘贴完整邀请，或输入 12 位会议号")
	}
	if strings.HasPrefix(origin, tailScheme) {
		if _, _, err := parseTailServer(origin); err != nil {
			return Invite{}, err
		}
		if err := (TailOptions{ProxyPort: c.Tail.ProxyPort}).Validate(); err != nil {
			return Invite{}, err
		}
		return Invite{origin, code}, nil
	}
	server, err := Server(origin)
	if err != nil {
		return Invite{}, err
	}
	if server == "" {
		return Invite{}, errors.New("请粘贴完整邀请，或先在设置里填写信令地址")
	}
	return Invite{server, code}, nil
}

// Prefer a private address on a physical adapter over a virtual bridge.
func localAddr() string {
	best, score := "127.0.0.1", 0
	interfaces, _ := net.Interfaces()
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagRunning == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := iface.Addrs()
		for _, a := range addrs {
			ip, _, err := net.ParseCIDR(a.String())
			if err != nil || ip.To4() == nil || !ip.IsPrivate() {
				continue
			}
			rank := 1
			if len(iface.HardwareAddr) == 6 {
				rank++
			}
			if strings.HasPrefix(iface.Name, "wl") || strings.HasPrefix(iface.Name, "en") || strings.HasPrefix(iface.Name, "eth") || strings.HasPrefix(iface.Name, "Wi-Fi") {
				rank++
			}
			if rank > score {
				best, score = ip.String(), rank
			}
		}
	}
	return best
}

func dialError(status int) error {
	switch status {
	case 404:
		return errors.New("会议不存在或已结束，请核对邀请")
	case 409:
		return errors.New("会议号已被使用，请重新创建")
	case 429:
		return fmt.Errorf("会议已满，最多 %d 人", MaxMembers)
	default:
		return errors.New("无法连接会议，请检查网络、邀请和信令地址")
	}
}
