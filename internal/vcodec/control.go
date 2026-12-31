package vcodec

import (
	"context"
	"sync"
)

// Control belongs to a single encoder generation. Settings never leak
// into a restarted camera or a subsequent screen share.
type Control struct {
	mu   sync.Mutex
	live chan Update
}
type Update struct {
	Bitrate int
	Key     bool
}
type controlKey struct{}

func WithControl(ctx context.Context, c *Control) context.Context {
	return context.WithValue(ctx, controlKey{}, c)
}
func ListenControl(ctx context.Context) (<-chan Update, func()) {
	c, _ := ctx.Value(controlKey{}).(*Control)
	if c == nil {
		return nil, func() {}
	}
	ch := make(chan Update, 1)
	c.mu.Lock()
	c.live = ch
	c.mu.Unlock()
	return ch, func() {
		c.mu.Lock()
		if c.live == ch {
			c.live = nil
		}
		c.mu.Unlock()
	}
}

// Apply never blocks the room loop. Combine bursts without losing an IDR request.
func (c *Control) Apply(u Update) bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.live == nil {
		return false
	}
	select {
	case old := <-c.live:
		u.Key = u.Key || old.Key
	default:
	}
	c.live <- u
	return true
}
