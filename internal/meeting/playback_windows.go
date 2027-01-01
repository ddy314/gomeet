//go:build windows

package meeting

import (
	"errors"
	"fmt"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	createOutputCOM = windows.NewLazySystemDLL("ole32.dll").NewProc("CoCreateInstance")
	clsidEnumerator = windows.GUID{Data1: 0xbcde0395, Data2: 0xe52f, Data3: 0x467c, Data4: [8]byte{0x8e, 0x3d, 0xc4, 0x57, 0x92, 0x91, 0x69, 0x2e}}
	iidEnumerator   = windows.GUID{Data1: 0xa95664d2, Data2: 0x9614, Data3: 0x4f35, Data4: [8]byte{0xa7, 0x46, 0xde, 0x8d, 0xb6, 0x36, 0x17, 0xe6}}
	iidAudioClient  = windows.GUID{Data1: 0x1cb9ad4c, Data2: 0xdbfa, Data3: 0x4c32, Data4: [8]byte{0xb1, 0x78, 0xc2, 0xf5, 0x68, 0xa7, 0x03, 0xb2}}
	iidRenderClient = windows.GUID{Data1: 0xf294acfc, Data2: 0x3146, Data3: 0x4483, Data4: [8]byte{0xa7, 0xbf, 0xad, 0xdc, 0xa7, 0xc2, 0x60, 0xe2}}
)

type outputCOM struct{ vtable *[15]uintptr }

func outputResult(op string, hr uintptr) error {
	if int32(hr) < 0 {
		return fmt.Errorf("WASAPI %s: HRESULT 0x%08x", op, uint32(hr))
	}
	return nil
}

// Keep setup arguments stable across stack growth in this wrapper.
//
//go:uintptrescapes
func (o *outputCOM) call(op string, slot int, args ...uintptr) error {
	var argv [9]uintptr
	argv[0] = uintptr(unsafe.Pointer(o))
	copy(argv[1:], args)
	hr, _, _ := syscall.SyscallN(o.vtable[slot], argv[:len(args)+1]...)
	return outputResult(op, hr)
}

func (o *outputCOM) release() {
	syscall.SyscallN(o.vtable[2], uintptr(unsafe.Pointer(o)))
}

func outputClient(id string) (*outputCOM, error) {
	const clsctxAll = 0x17
	var enumerator, device, client *outputCOM
	hr, _, _ := createOutputCOM.Call(uintptr(unsafe.Pointer(&clsidEnumerator)), 0, clsctxAll,
		uintptr(unsafe.Pointer(&iidEnumerator)), uintptr(unsafe.Pointer(&enumerator)))
	if err := outputResult("CoCreateInstance", hr); err != nil {
		return nil, err
	}
	defer enumerator.release()
	if id == "" {
		// eRender, eConsole, as in the device list.
		if err := enumerator.call("GetDefaultAudioEndpoint", 4, 0, 0, uintptr(unsafe.Pointer(&device))); err != nil {
			return nil, err
		}
	} else {
		name, err := windows.UTF16PtrFromString(id)
		if err != nil {
			return nil, err
		}
		if err := enumerator.call("GetDevice", 5, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&device))); err != nil {
			return nil, err
		}
	}
	defer device.release()
	if err := device.call("Activate", 3, uintptr(unsafe.Pointer(&iidAudioClient)), clsctxAll, 0, uintptr(unsafe.Pointer(&client))); err != nil {
		return nil, err
	}
	return client, nil
}

// Own the render loop on the mixer's worker. gominiaudio v0.0.5 can panic
// on its own thread before the mixer gets a chance to check the buffer.
func playOutput(id string, quit <-chan struct{}, write func([]byte)) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := windows.CoInitializeEx(0, windows.COINIT_MULTITHREADED); err != nil && err != syscall.Errno(windows.S_FALSE) {
		return err
	}
	defer windows.CoUninitialize()
	event, err := windows.CreateEvent(nil, 0, 0, nil)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(event)
	client, err := outputClient(id)
	if err != nil {
		return err
	}
	defer client.release()

	// Shared mode, one 20 ms frame of mono float32. Let the audio engine
	// convert to the selected endpoint's channel layout and sample rate.
	format := struct {
		tag, channels           uint16
		rate, bytesPerSecond    uint32
		blockAlign, bits, extra uint16
	}{3, 1, sampleRate, sampleRate * 4, 4, 32, 0}
	const (
		eventCallback  = 0x00040000
		srcQuality     = 0x08000000
		autoConvertPCM = 0x80000000
		flags          = eventCallback | autoConvertPCM | srcQuality
		duration       = uintptr(frameTime / 100) // REFERENCE_TIME in 100 ns units
	)
	if runtime.GOARCH == "386" {
		err = client.call("Initialize", 3, 0, flags, duration, 0, 0, 0, uintptr(unsafe.Pointer(&format)), 0)
	} else {
		err = client.call("Initialize", 3, 0, flags, duration, 0, uintptr(unsafe.Pointer(&format)), 0)
	}
	if err != nil {
		return err
	}
	var capacity uint32
	if err := client.call("GetBufferSize", 4, uintptr(unsafe.Pointer(&capacity))); err != nil {
		return err
	}
	if err := client.call("SetEventHandle", 13, uintptr(event)); err != nil {
		return err
	}
	var render *outputCOM
	if err := client.call("GetService", 14, uintptr(unsafe.Pointer(&iidRenderClient)), uintptr(unsafe.Pointer(&render))); err != nil {
		return err
	}
	defer render.release()
	if err := fillOutput(client, render, capacity, write); err != nil {
		return err
	}
	if err := client.call("Start", 10); err != nil {
		return err
	}
	defer client.call("Stop", 11)
	for {
		select {
		case <-quit:
			return nil
		default:
		}
		status, err := windows.WaitForSingleObject(event, 40)
		if err != nil {
			return err
		}
		if status == uint32(windows.WAIT_TIMEOUT) {
			continue
		}
		if err := fillOutput(client, render, capacity, write); err != nil {
			return err
		}
	}
}

// Pass out parameters directly to SyscallN so they stay valid without
// allocating on each render event. Use the same checks for the initial fill.
func fillOutput(client, render *outputCOM, capacity uint32, write func([]byte)) error {
	var padding uint32
	hr, _, _ := syscall.SyscallN(client.vtable[6], uintptr(unsafe.Pointer(client)), uintptr(unsafe.Pointer(&padding)))
	if err := outputResult("GetCurrentPadding", hr); err != nil {
		return err
	}
	if padding > capacity {
		return errors.New("WASAPI padding exceeds buffer size")
	}
	if padding == capacity {
		return nil
	}
	frames := capacity - padding
	var data *byte
	hr, _, _ = syscall.SyscallN(render.vtable[3], uintptr(unsafe.Pointer(render)), uintptr(frames), uintptr(unsafe.Pointer(&data)))
	if err := outputResult("GetBuffer", hr); err != nil {
		return err
	}
	if data == nil {
		// Pair every successful GetBuffer with ReleaseBuffer, then let
		// the mixer reopen the device without consuming any queued audio.
		const silent = 2
		syscall.SyscallN(render.vtable[4], uintptr(unsafe.Pointer(render)), uintptr(frames), silent)
		return errors.New("WASAPI returned a nil render buffer")
	}
	write(unsafe.Slice(data, int(frames)*4))
	hr, _, _ = syscall.SyscallN(render.vtable[4], uintptr(unsafe.Pointer(render)), uintptr(frames), 0)
	return outputResult("ReleaseBuffer", hr)
}
