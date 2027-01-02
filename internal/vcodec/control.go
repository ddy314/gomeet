package vcodec

import (
	"context"
	"sync"
	"time"
)

// CaptureMeter is shared across encoder restarts within a single share.
// It counts buffers from the portal (including keepalives), after the
// leaky queue and immediately before scaling, respectively.
type CaptureMeter struct {
	mu     sync.Mutex
	mode   string
	poll   func()
	counts [4]int64
}

// Sample native counters on the room clock, even while the encoder is
// stuck in emit. Detach waits for any in-flight read before gst_close.
func (m *CaptureMeter) attach(mode string, read func(*uint32)) func() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.mode = mode
	var prev [4]uint32
	m.poll = func() {
		var counts [4]uint32
		read(&counts[0])
		for i, v := range counts {
			m.counts[i] += int64(v - prev[i])
		}
		prev = counts
	}
	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.poll()
		m.mode, m.poll = "", nil
	}
}

type CaptureRates struct {
	Mode                              string
	Input, Queued, Selected, Repeated int
}

func (m *CaptureMeter) Rates(elapsed time.Duration) CaptureRates {
	m.mu.Lock()
	defer m.mu.Unlock()
	if elapsed <= 0 {
		return CaptureRates{}
	}
	if m.poll != nil {
		m.poll()
	}
	var fps [4]int
	for i := range fps {
		fps[i] = int(float64(m.counts[i])/elapsed.Seconds() + 0.5)
		m.counts[i] = 0
	}
	if m.mode == "" {
		return CaptureRates{}
	}
	return CaptureRates{Mode: m.mode, Input: fps[0], Queued: fps[1], Selected: fps[2], Repeated: fps[3]}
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
