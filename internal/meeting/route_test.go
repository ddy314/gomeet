package meeting

import (
	"net"
	"testing"
)

func TestDirectRoutes(t *testing.T) {
	for _, address := range []string{"127.0.0.1", "192.168.0.1", "28.0.0.2", "198.18.1.10", "198.19.0.1", "::1", "224.0.0.251", "not-an-ip"} {
		if realServer(net.ParseIP(address)) {
			t.Errorf("accepted %s as a STUN endpoint", address)
		}
	}
	if !realServer(net.ParseIP("162.159.207.0")) {
		t.Fatal("rejected public IPv4")
	}
	_, normal, err := networkSettings(t.Context(), false, System)
	if err != nil || len(normal.ICEServers) != 1 || len(normal.ICEServers[0].URLs) != 2 {
		t.Fatal("system route lost its STUN servers")
	}
	for _, mode := range []string{System, Direct4, Direct6, Dual} {
		if _, local, err := networkSettings(t.Context(), true, mode); err != nil || len(local.ICEServers) != 0 {
			t.Fatal("private rooms must not use STUN")
		}
	}
}

func TestTailnetJoinUsesCompleteInvite(t *testing.T) {
	cfg := Config{Name: "guest", Server: "wss://example.org", Tail: TailOptions{Enabled: true, Address: testNode}, Input: "ABCDEFGH2345"}
	if _, err := cfg.Resolve(); err == nil {
		t.Fatal("Tailscale must not send bare codes to a Worker")
	}
	cfg.Input = "wss://example.org/v1/rooms/ABCDEFGH2345"
	got, err := cfg.Resolve()
	if err != nil || got.Tailnet() || got.URL() != cfg.Input {
		t.Fatal("normal invitation was overridden")
	}
	cfg.Input = tailScheme + testNode + "/bad" + roomPath + "ABCDEFGH2345"
	if _, err = cfg.Resolve(); err == nil {
		t.Fatal("accepted a malformed certificate fingerprint")
	}
}
