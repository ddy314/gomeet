package relay_test

import (
	"encoding/binary"
	"strconv"
	"testing"
	"time"

	"github.com/ddy314/gomeet/internal/relay"
	"github.com/ddy314/gomeet/internal/relaytest"
)

// Stall a room's event loop during a burst on the reliable stream, then
// deliver live speech over the independent QUIC datagram path. No packets
// are injected below the TLS/QUIC layer.
func TestSpeechBehindVideo(t *testing.T) {
	endpoint := relaytest.Start(t)
	connect := func(kind, name, code string) (*relay.Conn, relay.Message) {
		t.Helper()
		c, err := relay.Dial(t.Context(), endpoint)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.Close)
		if c.TCP() {
			t.Fatal("missing QUIC")
		}
		if err := c.Send(relay.Message{Type: kind, Code: code, Access: endpoint.Access, Member: relay.Member{Name: name}}); err != nil {
			t.Fatal(err)
		}
		w, err := c.Receive(2 * time.Second)
		if err != nil || w.Type != "welcome" {
			t.Fatal("missing welcome", err)
		}
		return c, w
	}
	src, host := connect("create", "A", "")
	dst, guest := connect("join", "B", host.Code)
	events := dst.Events(t.Context())
	for _, count := range []int{40, 64} {
		t.Run(strconv.Itoa(count), func(t *testing.T) {
			send := func(m relay.Message) {
				t.Helper()
				if m.Type == "media" {
					m.To = guest.Member.ID
				}
				if err := src.Send(m); err != nil {
					t.Fatal(err)
				}
			}
			frame := relay.Message{Type: "media", Packet: make([]byte, 1024)}
			for i := range count {
				binary.BigEndian.PutUint16(frame.Packet, uint16(i))
				send(frame)
			}
			send(relay.Message{Type: "mute", Muted: true})
			deadline := time.Now().Add(time.Second)
			for len(events) < min(cap(events), count) {
				if time.Now().After(deadline) {
					t.Fatal("video backlog did not arrive")
				}
				time.Sleep(time.Millisecond)
			}
			speech := relay.Message{Type: "media", Packet: make([]byte, 308)}
			for i := range 3 {
				speech.Packet[0] = byte(i)
				send(speech)
				time.Sleep(20 * time.Millisecond)
			}
			video, audio, first := 0, 0, -1
			muted := false
			timeout := time.After(time.Second)
			start := time.Now()
			for !muted || audio != 3 {
				select {
				case <-timeout:
					t.Fatalf("after %d videos, received %d/3 speech packets, mute=%v", video, audio, muted)
				case m := <-events:
					switch {
					case m.Type == "mute" && m.Muted && video == count:
						muted = true
					case m.Type == "media" && len(m.Packet) == 1024 && int(binary.BigEndian.Uint16(m.Packet)) == video:
						video++
						time.Sleep(time.Millisecond)
					case m.Type == "media" && len(m.Packet) == len(speech.Packet) && int(m.Packet[0]) == audio:
						if audio == 0 {
							first = video
							t.Logf("first speech after %d videos, %v after resuming", first, time.Since(start))
						}
						audio++
					default:
						t.Fatalf("stream or speech order violated at video=%d audio=%d", video, audio)
					}
				}
			}
			if first > 8 {
				t.Errorf("live speech waited behind %d video records", first)
			}
		})
	}
}
