package vcodec

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// CaptureMeter is shared across encoder restarts within a single share.
// It counts buffers from the portal (including keepalives), after the
// leaky queue and immediately before scaling, respectively.
type CaptureMeter struct {
	mode   atomic.Pointer[string]
	counts [4]atomic.Int64
}

type CaptureRates struct {
	Mode                              string
	Input, Queued, Selected, Repeated int
}

func (m *CaptureMeter) Rates(elapsed time.Duration) CaptureRates {
	mode := m.mode.Load()
	if elapsed <= 0 {
		return CaptureRates{}
	}
	var fps [4]int
	for i := range fps {
		fps[i] = int(float64(m.counts[i].Swap(0))/elapsed.Seconds() + 0.5)
	}
	if mode == nil {
		return CaptureRates{}
	}
	return CaptureRates{Mode: *mode, Input: fps[0], Queued: fps[1], Selected: fps[2], Repeated: fps[3]}
}

// Control belongs to a single encoder generation. Settings never leak
// into a restarted camera or a subsequent screen share.
type Control struct {
	Capture *CaptureMeter
	mu      sync.Mutex
	live    chan Update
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
