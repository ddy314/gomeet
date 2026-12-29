//go:build amd64 && ((linux && !android) || windows)

package accelerator

import (
	_ "embed"
	"errors"
	"fmt"
	"math"
	"runtime"
	"unsafe"
)

//go:embed ssm.cl
var ssmSource []byte

const ssmModelSize = (768+1)*1024 + 2*1024 + 2*(1024+1)*1024 + (1024+1)*128

// SSMDevice owns one stream. Use it from a single worker, including Close.
// The state lives after the masks in the result buffer, so the CPU fallback
// gets a synchronized checkpoint without a second driver round trip.
type SSMDevice struct {
	dev                 Device
	ready, resetPending bool
	// Keep the layout in sync with ssm.cl. Normal frames upload only input
	// and download mask + state. On resync extend the upload to include the
	// adjacent state + FiLM, avoiding additional blocking driver calls.
	frame struct {
		mask  [2][128]float32
		state [1024]float32
		film  [2048]float32
		input [2][768]float32
	}
}

// OpenSSM loads only the streaming layers. The initial state and FiLM are
// zero (generic enhancement). The decay vector must contain post-sigmoid values.
func OpenSSM(weights []float32) (*SSMDevice, error) {
	if len(weights) != ssmModelSize {
		return nil, fmt.Errorf("OpenCL: expected %d SSM weights, got %d", ssmModelSize, len(weights))
	}
	packed := make([]float32, len(weights))
	pos := transposeLinear(packed, weights, 768, 1024)
	copy(packed[pos:pos+2048], weights[pos:pos+2048]) // d and c
	pos += 2048
	for _, width := range [...]int{1024, 1024, 128} {
		pos += transposeLinear(packed[pos:], weights[pos:], 1024, width)
	}
	s := new(SSMDevice)
	if err := s.dev.initKernel(ssmSource, "ssm", 1024, 1); err != nil {
		s.Close()
		return nil, err
	}
	if err := s.dev.initBuffers(
		bufferSpec{memReadOnly | memCopyHostPtr, ssmModelSize * 4, &packed[0]},
		bufferSpec{memReadWrite | memCopyHostPtr, unsafe.Sizeof(s.frame), &s.frame.mask[0][0]},
	); err != nil {
		s.Close()
		return nil, err
	}
	s.ready = true
	return s, nil
}

// Reset copies the state and FiLM for the next dispatch, e.g. after CPU
// inference or a change of speaker. It requires no driver synchronization.
func (s *SSMDevice) Reset(state *[1024]float32, film *[2048]float32) error {
	if s == nil || s.dev.kernel == 0 || state == nil || film == nil {
		return errors.New("OpenCL: invalid SSM device, state or FiLM")
	}
	s.frame.state, s.frame.film = *state, *film
	s.ready, s.resetPending = true, true
	return nil
}

// Infer advances exactly two consecutive hops. On failure the caller's
// output and next state are untouched. Reset before reusing a stream whose
// result was rejected or whose worker missed a deadline.
func (s *SSMDevice) Infer(input *[2][768]float32, output *[2][128]float32, next *[1024]float32) error {
	if s == nil || !s.ready || input == nil || output == nil || next == nil {
		return errors.New("OpenCL: invalid SSM stream or input/output")
	}
	s.ready = false
	d := &s.dev
	cl := &d.cl
	// The in-order queue needs only one blocking operation. Keep the input
	// pinned until that read completes, draining the queue on errors.
	offset, data := unsafe.Offsetof(s.frame.input), &input[0][0]
	if s.resetPending {
		s.frame.input = *input
		offset, data = unsafe.Offsetof(s.frame.state), &s.frame.state[0]
	}
	var pin runtime.Pinner
	pin.Pin(data)
	defer pin.Unpin()
	if err := status("upload", cl.EnqueueWriteBuffer(d.queue, d.buffers[1], 0, offset, unsafe.Sizeof(s.frame)-offset, data, 0, 0, 0)); err != nil {
		return err
	}
	if err := status("dispatch", cl.EnqueueNDRangeKernel(d.queue, d.kernel, 1, 0, &d.globalSize, &d.groupSize, 0, 0, 0)); err != nil {
		cl.Finish(d.queue)
		return err
	}
	if err := status("download", cl.EnqueueReadBuffer(d.queue, d.buffers[1], 1, 0, unsafe.Offsetof(s.frame.film), &s.frame.mask[0][0], 0, 0, 0)); err != nil {
		cl.Finish(d.queue)
		return err
	}
	for i := range s.frame.mask {
		for j, v := range s.frame.mask[i] {
			if j < 64 && !(v >= 0 && v <= 1) || j >= 64 && !(v >= -0.5 && v <= 0.5) {
				return errors.New("OpenCL: invalid complex mask")
			}
		}
	}
	for _, v := range s.frame.state {
		if !(v >= -math.MaxFloat32 && v <= math.MaxFloat32) {
			return errors.New("OpenCL: invalid SSM state")
		}
	}
	*output, *next = s.frame.mask, s.frame.state
	s.ready, s.resetPending = true, false
	return nil
}

func (s *SSMDevice) Close() {
	if s != nil {
		s.ready = false
		s.dev.Close()
	}
}
