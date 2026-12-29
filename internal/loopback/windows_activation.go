//go:build windows

package loopback

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	activateAsync = windows.NewLazySystemDLL("mmdevapi.dll").NewProc("ActivateAudioInterfaceAsync")
	iidUnknown    = windows.GUID{Data4: [8]byte{0xc0, 0, 0, 0, 0, 0, 0, 0x46}}
	iidAgile      = windows.GUID{Data1: 0x94ea2b94, Data2: 0xe9cc, Data3: 0x49e0, Data4: [8]byte{0xc0, 0xff, 0xee, 0x64, 0xca, 0x8f, 0x5b, 0x90}}
	iidCompletion = windows.GUID{Data1: 0x41d949ab, Data2: 0x9862, Data3: 0x444a, Data4: [8]byte{0x80, 0xf6, 0xc2, 0x61, 0x33, 0x4d, 0xa5, 0xeb}}
	iidClient     = windows.GUID{Data1: 0x1cb9ad4c, Data2: 0xdbfa, Data3: 0x4c32, Data4: [8]byte{0xb1, 0x78, 0xc2, 0xf5, 0x68, 0xa7, 0x03, 0xb2}}
	iidCapture    = windows.GUID{Data1: 0xc8adbd64, Data2: 0xe71e, Data3: 0x48a0, Data4: [8]byte{0xa4, 0xde, 0x18, 0x5c, 0x39, 0x5c, 0xd3, 0x17}}
)

type comObject struct{ vtable *[15]uintptr }

func (o *comObject) release() {
	syscall.SyscallN(o.vtable[2], uintptr(unsafe.Pointer(o)))
}

func hresult(name string, hr uint32) error {
	if int32(hr) < 0 {
		return fmt.Errorf("WASAPI %s: HRESULT 0x%08x", name, hr)
	}
	return nil
}

//go:uintptrescapes
func (o *comObject) call(name string, slot int, args ...uintptr) error {
	var argv [9]uintptr
	argv[0] = uintptr(unsafe.Pointer(o))
	copy(argv[1:], args)
	hr, _, _ := syscall.SyscallN(o.vtable[slot], argv[:len(args)+1]...)
	return hresult(name, uint32(hr))
}

// AUDIOCLIENT_ACTIVATION_PARAMS and its enclosing PROPVARIANT (VT_BLOB).
// The pointer in the BLOB is naturally aligned on both Win32 and Win64.
type processParams struct {
	activationType, pid, mode uint32
}

type blobVariant struct {
	vt       uint16
	reserved [3]uint16
	size     uint32
	data     *processParams
}

// IActivateAudioInterfaceCompletionHandler can outlive the caller when
// canceled. Keep it and its parameters pinned through the final COM Release.
type activation struct {
	vtable *[4]uintptr
	refs   atomic.Int32
	done   chan struct{}
	params processParams
	blob   blobVariant
}

var pending sync.Map
var completionTable = [4]uintptr{
	windows.NewCallback((*activation).query),
	windows.NewCallback((*activation).addRef),
	windows.NewCallback((*activation).release),
	windows.NewCallback((*activation).completed),
}

func newActivation() *activation {
	const (
		processLoopback    = 1
		excludeProcessTree = 1
		vtBlob             = 65
	)
	a := &activation{
		vtable: &completionTable, done: make(chan struct{}),
		params: processParams{activationType: processLoopback, pid: uint32(os.Getpid()), mode: excludeProcessTree},
	}
	a.blob = blobVariant{vt: vtBlob, size: uint32(unsafe.Sizeof(a.params)), data: &a.params}
	a.refs.Store(1)
	pin := new(runtime.Pinner)
	pin.Pin(a)
	pending.Store(a, pin)
	return a
}

func (a *activation) query(iid *windows.GUID, out **activation) uintptr {
	if iid == nil || out == nil {
		return 0x80004003 // E_POINTER
	}
	switch *iid {
	case iidUnknown, iidCompletion, iidAgile:
		a.addRef()
		*out = a
		return 0
	}
	*out = nil
	return 0x80004002 // E_NOINTERFACE
}

func (a *activation) addRef() uintptr { return uintptr(a.refs.Add(1)) }

func (a *activation) release() uintptr {
	n := a.refs.Add(-1)
	if n == 0 {
		pin, _ := pending.LoadAndDelete(a)
		pin.(*runtime.Pinner).Unpin()
	}
	return uintptr(n)
}

func (a *activation) completed(_ *comObject) uintptr {
	close(a.done)
	return 0
}

func activateProcessLoopback(ctx context.Context) (*comObject, error) {
	if err := activateAsync.Find(); err != nil {
		return nil, fmt.Errorf("系统不支持进程回环录音: %w", err)
	}
	path, _ := windows.UTF16PtrFromString(`VAD\Process_Loopback`)
	a := newActivation()
	defer a.release()
	var operation *comObject
	hr, _, _ := activateAsync.Call(uintptr(unsafe.Pointer(path)), uintptr(unsafe.Pointer(&iidClient)), uintptr(unsafe.Pointer(&a.blob)), uintptr(unsafe.Pointer(a)), uintptr(unsafe.Pointer(&operation)))
	if err := hresult("ActivateAudioInterfaceAsync", uint32(hr)); err != nil {
		return nil, err
	}
	defer operation.release()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(10 * time.Second):
		return nil, errors.New("等待系统音频激活超时")
	case <-a.done:
	}
	var result uint32
	var unknown *comObject
	if err := operation.call("GetActivateResult", 3, uintptr(unsafe.Pointer(&result)), uintptr(unsafe.Pointer(&unknown))); err != nil {
		return nil, err
	}
	if err := hresult("ProcessLoopback", result); err != nil {
		return nil, err
	}
	if unknown == nil {
		return nil, errors.New("无法激活系统音频")
	}
	defer unknown.release()
	var client *comObject
	if err := unknown.call("QueryInterface(IAudioClient)", 0, uintptr(unsafe.Pointer(&iidClient)), uintptr(unsafe.Pointer(&client))); err != nil {
		return nil, err
	}
	return client, nil
}
