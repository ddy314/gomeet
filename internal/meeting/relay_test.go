package meeting

import (
	"net"
	"os"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
)

// Model a network with no usable direct candidates. Only the first member's
// direct path is disabled. Relay traffic must travel via the real WebSocket.
func blockDirect(t *testing.T, c *client) {
	t.Helper()
	var settings webrtc.SettingEngine
	settings.SetIPFilter(func(net.IP) bool { return false })
	api, err := voiceAPI(settings)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	c.enqueue(func(r *room) error {
		r.api = api
		r.rtc = webrtc.Configuration{}
		close(done)
		return nil
	})
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("session not ready")
	}
}

func TestRelay(t *testing.T) {
	t.Run("preferred", func(t *testing.T) { relayCall(t, "", true) })
	t.Run("blocked", func(t *testing.T) { relayCall(t, "", false) })
	t.Run("Worker", func(t *testing.T) {
		server := os.Getenv("GOMEET_TEST_WORKER")
		if server == "" {
			t.Skip("set GOMEET_TEST_WORKER to exercise the Worker")
		}
		relayCall(t, server, false)
	})
}

func relayCall(t *testing.T, server string, prefer bool) {
	a := start(t, Config{Name: "A", Server: server, Create: true, PreferRelay: prefer}, 450, 900)
	first := a.wait(t, func(s State) bool { return s.Self.Muted })
	if !prefer {
		blockDirect(t, a)
	}
	began := time.Now()
	b := start(t, Config{Name: "B", Input: first.Invite.URL(), MicOn: true}, 900, 450)
	connected := func(s State) bool {
		if len(s.Others) != 1 {
			return false
		}
		if !prefer && s.Others[0].Status == Connected {
			t.Fatal("unexpected direct path")
		}
		return s.Others[0].Status == Relayed
	}
	a.wait(t, connected)
	b.wait(t, connected)
	t.Log("relay active after", time.Since(began))
	a.waitAudio(t)
	if b.heard.Load() != 0 {
		t.Fatal("muted client transmitted")
	}
	a.ToggleMic()
	b.waitAudio(t)
	a.ToggleMic()
	b.wait(t, func(s State) bool { return s.Others[0].Muted })
	time.Sleep(350 * time.Millisecond)
	before := b.heard.Load()
	time.Sleep(200 * time.Millisecond)
	if b.heard.Load() != before {
		t.Fatal("audio continued after mute")
	}
	a.ToggleMic()
	b.waitAudio(t)
	t.Logf("decoded A=%d B=%d tone frames", a.heard.Load(), b.heard.Load())
	b.stop(t)
	a.wait(t, func(s State) bool { return len(s.Others) == 0 })
	a.stop(t)
}

// Switching an active pair must not replace an unrelated direct connection,
// interrupt the shared encoder or require leaving and rejoining the room.
func TestMixedConnections(t *testing.T) {
	a := start(t, Config{Name: "A", Create: true, MicOn: true}, 450, 900)
	invite := a.wait(t, func(s State) bool { return !s.Self.Muted }).Invite.URL()
	b := start(t, Config{Name: "B", Input: invite, MicOn: true}, 900, 450)
	a.waitAudio(t)
	b.waitAudio(t)
	c := start(t, Config{Name: "C", Input: invite, MicOn: true}, 600, 450)
	c.wait(t, func(s State) bool {
		return len(s.Others) == 2 && s.Others[0].Status == Connected && s.Others[1].Status == Connected
	})
	c.waitAudio(t)
	a.SetPreferRelay(true)
	a.wait(t, func(s State) bool {
		return len(s.Others) == 2 && s.Others[0].Status == Relayed && s.Others[1].Status == Relayed
	})
	for _, other := range []*client{b, c} {
		other.wait(t, func(s State) bool {
			if len(s.Others) != 2 {
				return false
			}
			for _, p := range s.Others {
				if (p.Name == "A" && p.Status != Relayed) || (p.Name != "A" && p.Status != Connected) {
					return false
				}
			}
			return true
		})
		other.waitAudio(t)
	}
	a.waitAudio(t)
	c.stop(t)
	b.waitAudio(t)
	b.stop(t)
	a.stop(t)
}
