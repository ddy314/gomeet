package meeting

import (
	"math/bits"
	"net"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

func (a adapter) bind(fd uintptr, network string) error {
	// IP_UNICAST_IF takes the interface index in network order.
	// IPV6_UNICAST_IF takes it in host order.
	const unicastIF = 31
	if strings.HasSuffix(network, "6") {
		if a.v6index == 0 {
			return windows.ERROR_NOT_FOUND
		}
		return windows.SetsockoptInt(windows.Handle(fd), windows.IPPROTO_IPV6, unicastIF, a.v6index)
	}
	if a.v4index == 0 {
		return windows.ERROR_NOT_FOUND
	}
	return windows.SetsockoptInt(windows.Handle(fd), windows.IPPROTO_IP, unicastIF, int(bits.ReverseBytes32(uint32(a.v4index))))
}

func adapters() []adapter {
	var out []adapter
	size := uint32(16 * 1024)
	for range 3 {
		b := make([]byte, size)
		first := (*windows.IpAdapterAddresses)(unsafe.Pointer(&b[0]))
		err := windows.GetAdaptersAddresses(windows.AF_UNSPEC, windows.GAA_FLAG_INCLUDE_GATEWAYS, 0, first, &size)
		if err == windows.ERROR_BUFFER_OVERFLOW {
			continue
		}
		if err != nil {
			return nil
		}
		for p := first; p != nil; p = p.Next {
			if p.OperStatus != windows.IfOperStatusUp || p.FirstGatewayAddress == nil || p.IfType != windows.IF_TYPE_ETHERNET_CSMACD && p.IfType != windows.IF_TYPE_IEEE80211 {
				continue
			}
			a := adapter{name: windows.UTF16PtrToString(p.FriendlyName), v4index: int(p.IfIndex), v6index: int(p.Ipv6IfIndex)}
			desc := strings.ToLower(a.name + " " + windows.UTF16PtrToString(p.Description))
			if strings.Contains(desc, "clash") || strings.Contains(desc, "virtual") || strings.Contains(desc, "wintun") || strings.Contains(desc, "tap-windows") {
				continue
			}
			for d := p.FirstDnsServerAddress; d != nil; d = d.Next {
				if ip := d.Address.IP(); ip.To4() != nil && !ip.IsLoopback() && ip.IsGlobalUnicast() {
					a.dns = append(a.dns, ip.String())
				}
			}
			for g := p.FirstGatewayAddress; g != nil; g = g.Next {
				if ip := net.IP(g.Address.IP()); ip.To4() != nil && ip.IsPrivate() {
					a.dns = append(a.dns, ip.String())
				}
			}
			out = append(out, a)
		}
		break
	}
	return out
}
