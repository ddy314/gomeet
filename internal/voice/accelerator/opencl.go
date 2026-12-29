//go:build amd64 && ((linux && !android) || windows)

// Package accelerator runs the streaming voice network on an optional OpenCL GPU.
package accelerator

import (
	_ "embed"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"unsafe"

	"github.com/ebitengine/purego"
)

//go:embed voice.cl
var source []byte

const (
	modelSize = (384+1)*768 + (768+1)*768 + (768+1)*64 +
		(1024+1)*768 + (768+1)*512 + (512+1)*64
	deviceTypeGPU       = 1 << 2
	kernelWorkGroupSize = 0x11b0
	memReadWrite        = 1 << 0
	memWriteOnly        = 1 << 1
	memReadOnly         = 1 << 2
	memCopyHostPtr      = 1 << 5
)

// OpenCL 1.x ABI on x64. Handles and size_t are pointer sized, cl_int
// and cl_uint are 32-bit, bitfields are 64-bit. Unused pointers are null.
type bindings struct {
	GetPlatformIDs          func(uint32, *uintptr, *uint32) int32
	GetDeviceIDs            func(uintptr, uint64, uint32, *uintptr, *uint32) int32
	CreateContext           func(uintptr, uint32, *uintptr, uintptr, uintptr, *int32) uintptr
	CreateCommandQueue      func(uintptr, uintptr, uint64, *int32) uintptr
	CreateProgramWithSource func(uintptr, uint32, **byte, *uintptr, *int32) uintptr
	BuildProgram            func(uintptr, uint32, *uintptr, uintptr, uintptr, uintptr) int32
	CreateKernel            func(uintptr, string, *int32) uintptr
	GetKernelWorkGroupInfo  func(uintptr, uintptr, uint32, uintptr, *uintptr, uintptr) int32
	CreateBuffer            func(uintptr, uint64, uintptr, *float32, *int32) uintptr
	SetKernelArg            func(uintptr, uint32, uintptr, *uintptr) int32
	EnqueueWriteBuffer      func(uintptr, uintptr, uint32, uintptr, uintptr, *float32, uint32, uintptr, uintptr) int32
	EnqueueNDRangeKernel    func(uintptr, uintptr, uint32, uintptr, *uintptr, *uintptr, uint32, uintptr, uintptr) int32
	EnqueueReadBuffer       func(uintptr, uintptr, uint32, uintptr, uintptr, *float32, uint32, uintptr, uintptr) int32
	Finish                  func(uintptr) int32
	ReleaseMemObject        func(uintptr) int32
	ReleaseKernel           func(uintptr) int32
	ReleaseProgram          func(uintptr) int32
	ReleaseCommandQueue     func(uintptr) int32
	ReleaseContext          func(uintptr) int32
}

func (cl *bindings) bind(lib library) error {
	v := reflect.ValueOf(cl).Elem()
	for i := range v.NumField() {
		name := "cl" + v.Type().Field(i).Name
		symbol, err := lib.lookup(name)
		if err != nil {
			return fmt.Errorf("OpenCL %s: %w", name, err)
		}
		purego.RegisterFunc(v.Field(i).Addr().Interface(), symbol)
	}
	return nil
}

// Device owns an in-order queue and immutable model. Use it from one
// goroutine and close it only after the last Infer returns.
type Device struct {
	lib                    library
	cl                     bindings
	context, queue, kernel uintptr
	buffers                [3]uintptr
	globalSize, groupSize  uintptr
	personal               uintptr
}

func status(op string, code int32) error {
	if code != 0 {
		return fmt.Errorf("OpenCL %s failed (%d)", op, code)
	}
	return nil
}

func (cl *bindings) gpu() (uintptr, error) {
	var count uint32
	if err := status("get platform count", cl.GetPlatformIDs(0, nil, &count)); err != nil {
		return 0, err
	}
	platforms := make([]uintptr, count)
	if count > 0 {
		if err := status("get platforms", cl.GetPlatformIDs(count, &platforms[0], nil)); err != nil {
			return 0, err
		}
	}
	var gpu uintptr
	last := errors.New("OpenCL: no GPU available")
	for _, platform := range platforms {
		code := cl.GetDeviceIDs(platform, deviceTypeGPU, 1, &gpu, nil)
		if code == 0 && gpu != 0 {
			return gpu, nil
		}
		if code != 0 && code != -1 { // CL_DEVICE_NOT_FOUND is normal on CPU-only platforms.
			last = status("get GPU", code)
		}
	}
	return 0, last
}

// Open copies the shared encoder, generic mask head and personal branch.
// Each layer stores row-major [output][input] weights followed by biases.
func Open(weights []float32) (*Device, error) {
	if len(weights) != modelSize {
		return nil, fmt.Errorf("OpenCL: expected %d weights, got %d", modelSize, len(weights))
	}
	d := new(Device)
	if err := d.initKernel(source, "voice", 768, 2); err != nil {
		d.Close()
		return nil, err
	}
	packed := transpose(weights)
	if err := d.initBuffers(
		bufferSpec{memReadOnly | memCopyHostPtr, modelSize * 4, &packed[0]},
		bufferSpec{memReadOnly, unsafe.Sizeof([2][640]float32{}), nil},
		bufferSpec{memWriteOnly, unsafe.Sizeof([2][128]float32{}), nil},
	); err != nil {
		d.Close()
		return nil, err
	}
	return d, nil
}

func (d *Device) initKernel(source []byte, name string, width, groups uintptr) error {
	lib, err := loadLibrary()
	if err != nil {
		return fmt.Errorf("load OpenCL: %w", err)
	}
	d.lib = lib
	cl := &d.cl
	if err := cl.bind(d.lib); err != nil {
		return err
	}
	gpu, err := cl.gpu()
	if err != nil {
		return err
	}
	var code int32
	d.context = cl.CreateContext(0, 1, &gpu, 0, 0, &code)
	if err := status("create context", code); err != nil {
		return err
	}
	d.queue = cl.CreateCommandQueue(d.context, gpu, 0, &code)
	if err := status("create queue", code); err != nil {
		return err
	}

	// OpenCL copies the source before returning. Pin the byte array
	// while the driver reads the pointer array.
	src, size := &source[0], uintptr(len(source))
	var pin runtime.Pinner
	pin.Pin(src)
	program := cl.CreateProgramWithSource(d.context, 1, &src, &size, &code)
	pin.Unpin()
	if err := status("create program", code); err != nil {
		return err
	}
	defer cl.ReleaseProgram(program)
	if err := status("build program", cl.BuildProgram(program, 1, &gpu, 0, 0, 0)); err != nil {
		return err
	}
	d.kernel = cl.CreateKernel(program, name, &code)
	if err := status("create kernel", code); err != nil {
		return err
	}

	var limit uintptr
	if err := status("query work-group size", cl.GetKernelWorkGroupInfo(d.kernel, gpu, kernelWorkGroupSize, unsafe.Sizeof(limit), &limit, 0)); err != nil {
		return err
	}
	if limit == 0 {
		return errors.New("OpenCL: invalid work-group limit")
	}
	// Prefer a full layer, then a multiple of 64 within the limit.
	d.groupSize = min(width, limit)
	if d.groupSize >= 64 {
		d.groupSize -= d.groupSize % 64
	}
	d.globalSize = groups * d.groupSize
	return nil
}

type bufferSpec struct {
	flags uint64
	bytes uintptr
	data  *float32
}

func (d *Device) initBuffers(specs ...bufferSpec) error {
	cl := &d.cl
	var code int32
	for i, buf := range specs {
		d.buffers[i] = cl.CreateBuffer(d.context, buf.flags, buf.bytes, buf.data, &code)
		if err := status("create buffer", code); err != nil {
			return err
		}
		if err := status("set argument", cl.SetKernelArg(d.kernel, uint32(i), unsafe.Sizeof(uintptr(0)), &d.buffers[i])); err != nil {
			return err
		}
	}
	return nil
}

func transpose(weights []float32) []float32 {
	packed := make([]float32, len(weights))
	offset := 0
	for _, layer := range [...]struct{ inputs, outputs int }{
		{384, 768}, {768, 768}, {768, 64},
		{1024, 768}, {768, 512}, {512, 64},
	} {
		offset += transposeLinear(packed[offset:], weights[offset:], layer.inputs, layer.outputs)
	}
	return packed
}

// Return the layer size, including the untransposed bias vector.
func transposeLinear(dst, src []float32, inputs, outputs int) int {
	for o := range outputs {
		for i := range inputs {
			dst[i*outputs+o] = src[o*inputs+i]
		}
	}
	start := inputs * outputs
	end := start + outputs
	copy(dst[start:end], src[start:end])
	return end
}

// Infer dispatches one work-group per hop of a single 20 ms audio frame.
// The first 64 masks are always generic. The remaining 64 are zero when
// personal is false, in which case the last three layers are skipped.
// Blocking transfers keep the driver from retaining Go memory between calls.
func (d *Device) Infer(input *[2][640]float32, output *[2][128]float32, personal bool) error {
	if d == nil || d.kernel == 0 || input == nil || output == nil {
		return errors.New("OpenCL: invalid device or input/output")
	}
	cl := &d.cl
	d.personal = 0
	if personal {
		d.personal = 1
	}
	if err := status("set mode", cl.SetKernelArg(d.kernel, 3, unsafe.Sizeof(d.personal), &d.personal)); err != nil {
		return err
	}
	if err := status("upload", cl.EnqueueWriteBuffer(d.queue, d.buffers[1], 1, 0, unsafe.Sizeof(*input), &input[0][0], 0, 0, 0)); err != nil {
		return err
	}
	if err := status("dispatch", cl.EnqueueNDRangeKernel(d.queue, d.kernel, 1, 0, &d.globalSize, &d.groupSize, 0, 0, 0)); err != nil {
		return err
	}
	if err := status("download", cl.EnqueueReadBuffer(d.queue, d.buffers[2], 1, 0, unsafe.Sizeof(*output), &output[0][0], 0, 0, 0)); err != nil {
		// A rejected read may have left the kernel running.
		cl.Finish(d.queue)
		return err
	}
	for hop := range output {
		for _, v := range output[hop] {
			if !(v >= 0 && v <= 1) {
				return errors.New("OpenCL: invalid sigmoid output")
			}
		}
	}
	return nil
}

// Close releases resources acquired even by a partially initialized device.
func (d *Device) Close() {
	if d == nil || d.lib == 0 {
		return
	}
	for _, buffer := range d.buffers {
		if buffer != 0 {
			d.cl.ReleaseMemObject(buffer)
		}
	}
	if d.kernel != 0 {
		d.cl.ReleaseKernel(d.kernel)
	}
	if d.queue != 0 {
		d.cl.ReleaseCommandQueue(d.queue)
	}
	if d.context != 0 {
		d.cl.ReleaseContext(d.context)
	}
	d.lib.close()
	*d = Device{}
}
