package voice

import (
	_ "embed"
	"encoding/binary"
	"math"
	"sync"
	"time"

	"github.com/ddy314/gomeet/internal/voice/accelerator"
)

//go:embed mask.bin
var model []byte

const parameters = (256+1)*192 + (192+1)*128 + (128+1)*64

var weights = sync.OnceValue(func() []float32 {
	if len(model) != parameters*4 {
		panic("bad embedded voice weights")
	}
	w := make([]float32, parameters)
	for i := range w {
		w[i] = math.Float32frombits(binary.LittleEndian.Uint32(model[4*i:]))
	}
	return w
})

func dense(w, x, y []float32, last bool) []float32 {
	n := len(x) * len(y)
	for j := range y {
		row := w[j*len(x) : (j+1)*len(x)]
		a, b, c, d := w[n+j], float32(0), float32(0), float32(0)
		for i := 0; i < len(row); i += 4 {
			a += row[i] * x[i]
			b += row[i+1] * x[i+1]
			c += row[i+2] * x[i+2]
			d += row[i+3] * x[i+3]
		}
		z := (a + b) + (c + d)
		if last {
			y[j] = 1 / (1 + float32(math.Exp(float64(-z))))
		} else {
			y[j] = max(0, z)
		}
	}
	return w[n+len(y):]
}

func inferCPU(x *[256]float32) (out [64]float32) {
	var a [192]float32
	var b [128]float32
	w := dense(weights(), x[:], a[:], false)
	w = dense(w, a[:], b[:], false)
	dense(w, b[:], out[:], true)
	return out
}

// The driver may compile a kernel on first use or stall while sharing the
// GPU with a screen encoder. Never let that stall the capture goroutine.
// One worker and no waiting input queue. Fall back on the SAME features.
type gpuWorker struct {
	input  chan [2][256]float32
	output chan [2][64]float32
	stop   chan struct{}
	timer  *time.Timer
}

var gpuSlot = make(chan struct{}, 1)

func startGPU() *gpuWorker {
	select {
	case gpuSlot <- struct{}{}:
	default:
		return nil
	}
	g := &gpuWorker{input: make(chan [2][256]float32), output: make(chan [2][64]float32), stop: make(chan struct{})}
	go func() {
		defer func() { <-gpuSlot }()
		d, err := accelerator.Open(weights())
		if err != nil {
			return
		}
		defer d.Close()
		var y [2][64]float32
		for {
			select {
			case <-g.stop:
				return
			case x := <-g.input:
				if d.Infer(&x, &y) != nil {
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

func (s *Stream) Close() {
	if g := s.gpu; g != nil {
		close(g.stop)
		s.gpu = nil
	}
}

func (s *Stream) infer(x *[2][256]float32) [2][64]float32 {
	if g := s.gpu; g != nil {
		select {
		case g.input <- *x:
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
					return result
				}
			case <-g.timer.C:
			}
			// Do not recycle a late reply as the mask for a later hop.
			s.Close()
		default: // device still initializing or unavailable
		}
	}
	return [2][64]float32{inferCPU(&x[0]), inferCPU(&x[1])}
}

func validMask(y *[64]float32) bool {
	for _, v := range y {
		if !(v >= 0 && v <= 1) {
			return false
		}
	}
	return true
}
