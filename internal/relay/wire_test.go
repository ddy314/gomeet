package relay_test

import (
	"context"
	"testing"
	"time"

	"github.com/ddy314/gomeet/internal/relay"
	"github.com/ddy314/gomeet/internal/relaytest"
)

func TestCancelIdleConnection(t *testing.T) {
	endpoint := relaytest.Start(t)
	ctx := t.Context()
	c, err := relay.Dial(ctx, endpoint)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err = c.Send(relay.Message{Type: "create", Access: endpoint.Access, Member: relay.Member{Name: "Test"}}); err != nil {
		t.Fatal(err)
	}
	m, err := c.Receive(3 * time.Second)
	if err != nil || m.Type != "welcome" {
		t.Fatal("invalid welcome", err)
	}
	child, stop := context.WithCancel(ctx)
	events := c.Events(child)
	stop()
	select {
	case _, ok := <-events:
		if ok {
			t.Error("expected closed stream")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("connection leaked")
	}
}
