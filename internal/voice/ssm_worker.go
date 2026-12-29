package voice

import (
	"time"

	"github.com/ddy314/gomeet/internal/voice/accelerator"
	"github.com/ddy314/gomeet/internal/voice/cpu"
)

type ssmRequest struct {
	x     [2][768]float32
	state [1024]float32
	film  *[2048]float32 // non-nil only to resync
}

type ssmResult struct {
	y     [2][128]float32
	state [1024]float32
}

type ssmWorker struct {
	in   chan ssmRequest
	out  chan ssmResult
	stop chan struct{}
	// Owned by the capture goroutine. There is at most one unanswered request.
	timer          *time.Timer
	dirty, pending bool
	pause          int
}

func startSSM() *ssmWorker {
	g := &ssmWorker{in: make(chan ssmRequest), out: make(chan ssmResult, 1), stop: make(chan struct{}), dirty: true}
	go func() {
		defer close(g.out)
		select {
		case gpuSlot <- struct{}{}:
			defer func() { <-gpuSlot }()
		case <-g.stop:
			return
		}
		dev, err := accelerator.OpenSSM(recurrentWeights())
		if err != nil {
			return
		}
		defer dev.Close()
		var res ssmResult
		// Reuse pinned input storage once the in-order read has completed.
		var req ssmRequest
		if dev.Infer(&req.x, &res.y, &res.state) != nil {
			return
		}
		for {
			select {
			case <-g.stop:
				return
			case req = <-g.in:
				if req.film != nil && dev.Reset(&req.state, req.film) != nil {
					return
				}
				if dev.Infer(&req.x, &res.y, &res.state) != nil {
					return
				}
				g.out <- res // Single buffered reply, including after cancellation.
			}
		}
	}()
	return g
}

func (g *ssmWorker) predict(m *ssmStream, x *[2][768]float32, stats *FrameStats) (ssmResult, bool) {
	if g.pause > 0 {
		g.pause--
		return ssmResult{}, false
	}
	if g.pending {
		// Late results are discarded. No new request can be queued behind
		// the old one, and CPU has already advanced past its checkpoint.
		select {
		case <-g.out:
			g.pending = false
		default:
			return ssmResult{}, false
		}
	}
	req := ssmRequest{x: *x}
	if g.dirty {
		req.state, req.film = m.state, m.film
	}
	select {
	case g.in <- req:
		if g.timer == nil {
			g.timer = time.NewTimer(3 * time.Millisecond)
		} else {
			g.timer.Reset(3 * time.Millisecond)
		}
		select {
		case result, ok := <-g.out:
			g.timer.Stop()
			if ok {
				g.dirty = false
				stats.GPU++
				return result, true
			}
		case <-g.timer.C:
			g.pending = true
			g.pause = 10
			stats.Timeouts++
		}
	default: // GPU still starting or unavailable
	}
	return ssmResult{}, false
}

func (s *Stream) inferSSM(x *[2][768]float32) (y [2][128]float32) {
	m := s.ssm
	if g := m.worker; g != nil {
		if res, ok := g.predict(m, x, &s.stats); ok {
			m.state = res.state
			return res.y
		}
		g.dirty = true
	}
	cpu.InferSSM(recurrentWeights(), x, &y, &m.state, m.film)
	return y
}
