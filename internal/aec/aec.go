// Package aec couples the final speaker mix to the microphone's WebRTC AEC3
// processor. It never feeds the resulting mic signal into system audio.
package aec

import (
	"os"
	"sync/atomic"
)

const (
	block     = 480 // 10 ms at 48 kHz, mono
	maxBlocks = 6
)

type api struct {
	create  func() uintptr
	process func(uintptr, *float32, int32, *float32, *float32) int32
	free    func(uintptr)
}

// Reference has one writer (the serialized device callback). The microphone
// owns the reader. No AEC or allocation runs on the audio output thread.
type Reference struct{ current atomic.Pointer[queue] }

type queue struct {
	ready   chan [block]float32
	partial [block]float32
	used    int
}

func newQueue() *queue { return &queue{ready: make(chan [block]float32, maxBlocks)} }

// Reset discards queued and partial periods after an output device change.
func (r *Reference) Reset() {
	if q := r.current.Load(); q != nil {
		r.current.CompareAndSwap(q, newQueue())
	}
}

func (r *Reference) Render(samples []float32) {
	q := r.current.Load()
	if q == nil {
		return
	}
	for len(samples) > 0 {
		n := copy(q.partial[q.used:], samples)
		samples = samples[n:]
		q.used += n
		if q.used != block {
			continue
		}
		q.used = 0
		select {
		case q.ready <- q.partial:
		default:
			// Drop the oldest block rather than delay playback for a
			// stalled capture thread. Only the callback sends.
			select {
			case <-q.ready:
			default:
			}
			q.ready <- q.partial
		}
	}
}

type Processor struct {
	lib     *api
	handle  uintptr
	ref     *Reference
	q       *queue
	render  [maxBlocks][block]float32
	output  [2 * block]float32
	started bool
}

// Open runs on the mic worker. Missing libraries and explicit opt-out
// return a nil processor, a no-op for both Process and Close.
func Open(r *Reference) *Processor {
	if r == nil || os.Getenv("GOMEET_AEC") == "0" {
		return nil
	}
	lib := load()
	if lib == nil {
		return nil
	}
	p := &Processor{lib: lib, handle: lib.create(), ref: r, q: newQueue()}
	if p.handle == 0 {
		return nil
	}
	r.current.Store(p.q)
	return p
}

func (p *Processor) Close() {
	if p != nil && p.handle != 0 {
		p.ref.current.Store(nil)
		p.lib.free(p.handle)
		p.handle = 0
	}
}

// Process modifies the mic frame only after both 10 ms blocks succeeded.
// Output discontinuities discard old room state. A backend failure bypasses
// cancellation until the microphone is reopened.
func (p *Processor) Process(mic *[2 * block]float32) {
	if p == nil || p.handle == 0 {
		return
	}
	if q := p.ref.current.Load(); q != p.q {
		p.lib.free(p.handle)
		p.handle = 0
		if q == nil {
			return
		}
		p.q = q
		p.started = false
		p.handle = p.lib.create()
		if p.handle == 0 {
			p.ref.current.Store(nil)
			return
		}
	}
	// Never wait for the speaker: an overflowing writer may drop the
	// oldest block at the same time as this capture frame is read.
	n := 0
drain:
	for n < len(p.render) {
		select {
		case p.render[n] = <-p.q.ready:
			n++
		default:
			break drain
		}
	}
	if n == 0 && !p.started {
		return
	}
	p.started = true
	if p.lib.process(p.handle, &p.render[0][0], int32(n), &mic[0], &p.output[0]) != 0 {
		p.Close()
		return
	}
	*mic = p.output
}
