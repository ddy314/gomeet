package voice

import (
	_ "embed"
	"encoding/binary"
	"math"
	"sync"
	"time"

	"github.com/ddy314/gomeet/internal/voice/accelerator"
	"github.com/ddy314/gomeet/internal/voice/cpu"
)

//go:embed mask.bin
var model []byte

var weights = sync.OnceValue(func() []float32 {
	if len(model) != cpu.Parameters*4 {
		panic("bad embedded voice weights")
	}
	w := make([]float32, cpu.Parameters)
	for i := range w {
		w[i] = math.Float32frombits(binary.LittleEndian.Uint32(model[4*i:]))
	}
	return w
})

// The driver may compile a kernel on first use or stall while sharing the
// GPU with a screen encoder. Never let that stall the capture goroutine.
// One worker and no waiting input queue. Fall back on the SAME features.
type gpuRequest struct {
	x        [2][640]float32
	personal bool
}

type gpuWorker struct {
	input     chan gpuRequest
	output    chan [2][128]float32
	stop      chan struct{}
	timer     *time.Timer
	completed uint64 // Accepted frame pairs, owned by the capture goroutine.
}

var gpuSlot = make(chan struct{}, 1)

func startGPU() *gpuWorker {
	g := &gpuWorker{input: make(chan gpuRequest), output: make(chan [2][128]float32), stop: make(chan struct{})}
	go func() {
		// The previous microphone may still be releasing its context.
		select {
		case gpuSlot <- struct{}{}:
			defer func() { <-gpuSlot }()
		case <-g.stop:
			return
		}
		d, err := accelerator.Open(weights())
		if err != nil {
			return
		}
		defer d.Close()
		var y [2][128]float32
		// Let the driver specialize both paths before any live deadlines.
		var silence [2][640]float32
		for _, personal := range []bool{false, true} {
			if d.Infer(&silence, &y, personal) != nil {
				return
			}
		}
		for {
			select {
			case <-g.stop:
				return
			case req := <-g.input:
				if d.Infer(&req.x, &y, req.personal) != nil {
					close(g.output)
					return
				}
				select {
				case <-g.stop:
					return
				case g.output <- y:
				}
			}
		}
	}()
	return g
}

// SetGPU changes the inference backend between frames. Both backends
// share the same overlap, spectral history and gain smoothing state.
func (s *Stream) SetGPU(enabled bool) {
	if s.ssm != nil {
		if enabled && s.ssm.worker == nil {
			s.ssm.worker = startSSM()
		} else if !enabled {
			s.Close()
		}
		return
	}
	if enabled && s.gpu == nil {
		s.gpu = startGPU()
	} else if !enabled {
		s.Close()
	}
}

func (s *Stream) Close() {
	if s.ssm != nil && s.ssm.worker != nil {
		close(s.ssm.worker.stop)
		s.ssm.worker = nil
	}
	if g := s.gpu; g != nil {
		close(g.stop)
		s.gpu = nil
	}
}

func (s *Stream) infer(x *[2][640]float32) [2][128]float32 {
	if g := s.gpu; g != nil {
		select {
		case g.input <- gpuRequest{*x, s.profile != nil}:
			const deadline = 3 * time.Millisecond
			if g.timer == nil {
				g.timer = time.NewTimer(deadline)
			} else {
				g.timer.Reset(deadline)
			}
			select {
			case result, ok := <-g.output:
				g.timer.Stop()
				if ok && validMask(&result[0]) && validMask(&result[1]) {
					g.completed++
					s.stats.GPU++
					return result
				}
			case <-g.timer.C:
				s.stats.Timeouts++
			}
			// Do not recycle a late reply as the mask for a later hop.
			s.Close()
		default: // device still initializing or unavailable
		}
	}
	var result [2][128]float32
	cpu.Infer(weights(), x, &result, s.profile != nil)
	return result
}

func validMask(y *[128]float32) bool {
	for _, v := range y {
		if !(v >= 0 && v <= 1) {
			return false
		}
	}
	return true
}
