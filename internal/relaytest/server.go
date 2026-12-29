// Package relaytest provides isolated local rooms for the desktop and media tests.
package relaytest

import (
	"errors"
	"math/rand/v2"
	"net"
	"strconv"
	"testing"

	"github.com/ddy314/gomeet/internal/relay"
)

func Start(t *testing.T) relay.Endpoint {
	t.Helper()
	identity, err := relay.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	// A TCP ephemeral port can fall inside a UDP exclusion range on
	// Windows. Retrying :0 can keep selecting adjacent unusable ports.
	// If the first bind fails, try independent loopback-only ports
	// below the Windows dynamic range. Both listeners must succeed.
	var s *relay.Server
	address := "127.0.0.1:0"
	for range 8 {
		s, err = relay.Listen(address, identity.TLS(), identity.Access)
		var op *net.OpError
		if !errors.As(err, &op) || op.Op != "listen" {
			break
		}
		address = "127.0.0.1:" + strconv.Itoa(16384+rand.IntN(32768))
	}
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	ctx := t.Context()
	go func() { done <- s.Serve(ctx) }()
	t.Cleanup(func() {
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	return identity.Client(s.Address())
}
