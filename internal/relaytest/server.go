// Package relaytest provides isolated local rooms for the desktop and media tests.
package relaytest

import (
	"errors"
	"syscall"
	"testing"

	"github.com/ddy314/gomeet/internal/relay"
)

func Start(t *testing.T) relay.Endpoint {
	t.Helper()
	identity, err := relay.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	// The kernel picks an ephemeral TCP port without checking UDP use.
	var s *relay.Server
	for range 8 {
		s, err = relay.Listen("127.0.0.1:0", identity.TLS(), identity.Access)
		if !errors.Is(err, syscall.EADDRINUSE) {
			break
		}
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
