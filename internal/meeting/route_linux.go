package meeting

import (
	"encoding/hex"
	"net"
	"os"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
)

func (a adapter) bind(fd uintptr, _ string) error {
	return unix.SetsockoptString(int(fd), unix.SOL_SOCKET, unix.SO_BINDTODEVICE, a.name)
}

func adapters() []adapter {
	var preferred, other []adapter
	routes, _ := os.ReadFile("/proc/net/route")
	resolv, _ := os.ReadFile("/etc/resolv.conf")
	ifaces, _ := net.Interfaces()
	for _, i := range ifaces {
		if i.Flags&net.FlagUp == 0 || i.Flags&(net.FlagLoopback|net.FlagPointToPoint) != 0 {
			continue
		}
		if _, err := os.Stat("/sys/class/net/" + i.Name + "/device"); err != nil {
			continue
		}
		a := adapter{name: i.Name}
		for _, line := range strings.Split(string(resolv), "\n") {
			f := strings.Fields(line)
			if len(f) < 2 || f[0] != "nameserver" {
				continue
			}
			if ip := net.ParseIP(f[1]); ip.To4() != nil && !ip.IsLoopback() && ip.IsGlobalUnicast() {
				a.dns = append(a.dns, ip.String())
			}
		}
		primary := false
		for _, line := range strings.Split(string(routes), "\n") {
			f := strings.Fields(line)
			if len(f) < 8 || f[0] != i.Name || f[1] != "00000000" || f[7] != "00000000" {
				continue
			}
			primary = true
			b, err := hex.DecodeString(f[2])
			if err != nil || len(b) != 4 {
				continue
			}
			gw := net.IPv4(b[3], b[2], b[1], b[0])
			if gw.IsPrivate() && !slices.Contains(a.dns, gw.String()) {
				a.dns = append(a.dns, gw.String())
			}
		}
		if primary {
			preferred = append(preferred, a)
		} else {
			other = append(other, a)
		}
	}
	return append(preferred, other...)
}
