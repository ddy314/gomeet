//go:build windows && (amd64 || arm64)

package capture

import (
	"context"
	"image"
	"syscall"
	"unsafe"

	"github.com/ddy314/gomeet/internal/vcodec"
	"golang.org/x/sys/windows"
)

type desktopOutput struct {
	monitor uintptr
	index   int
	size    image.Point
}

func openDirect(_ context.Context, s Source) (Direct, error) {
	if !s.Window && s.ID != 0 && vcodec.PreferredEncoder() != "libx264" {
		if out, ok := desktopMonitor(uintptr(s.ID)); ok {
			return out, nil
		}
	}
	return nil, nil
}

func (o desktopOutput) Close() {}

func (o desktopOutput) Encode(ctx context.Context, opts vcodec.Options, emit func([]byte)) error {
	// Never substitute the primary monitor or a full screen for a window.
	// Recheck the mapping on every start and before forwarding the first IDR.
	if actual, ok := desktopMonitor(o.monitor); !ok || actual != o {
		return ErrFallback
	}
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	checked := false
	err := vcodec.EncodeDesktop(child, opts, o.index, o.size, func(unit []byte) {
		if !checked {
			if actual, ok := desktopMonitor(o.monitor); !ok || actual != o {
				cancel()
				return
			}
			checked = true
		}
		if child.Err() == nil {
			emit(unit)
		}
	})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return ErrFallback
	}
	return nil
}

// MyGo display IDs are HMONITORs. Their ordering need not match DXGI.
// Match only unrotated outputs on the specific adapter used by FFmpeg.
func desktopMonitor(monitor uintptr) (desktopOutput, bool) {
	create := windows.NewLazySystemDLL("dxgi.dll").NewProc("CreateDXGIFactory1")
	if create.Find() != nil {
		return desktopOutput{}, false
	}
	// IID_IDXGIFactory1.
	iid := windows.GUID{Data1: 0x770aae78, Data2: 0xf26f, Data3: 0x4dba, Data4: [8]byte{0xa8, 0x29, 0x25, 0x3c, 0x83, 0xd1, 0xb3, 0x87}}
	var factory, adapter *dxgiObject
	hr, _, _ := create.Call(uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&factory)))
	if int32(hr) < 0 || factory == nil {
		return desktopOutput{}, false
	}
	defer dxgiCall(factory, 2)
	if !dxgiCall(factory, 12, 0, uintptr(unsafe.Pointer(&adapter))) || adapter == nil {
		return desktopOutput{}, false
	} // EnumAdapters1
	defer dxgiCall(adapter, 2)
	for index := 0; index < 64; index++ {
		var out *dxgiObject
		if !dxgiCall(adapter, 7, uintptr(index), uintptr(unsafe.Pointer(&out))) || out == nil {
			break
		} // EnumOutputs
		var desc struct {
			Name               [32]uint16
			Bounds             windows.Rect
			Attached, Rotation uint32
			Monitor            uintptr
		}
		ok := dxgiCall(out, 7, uintptr(unsafe.Pointer(&desc))) // IDXGIOutput::GetDesc
		dxgiCall(out, 2)
		if ok && desc.Monitor == monitor && desc.Attached != 0 && desc.Rotation == 1 {
			r := desc.Bounds
			size := image.Pt(int(r.Right-r.Left), int(r.Bottom-r.Top))
			return desktopOutput{monitor, index, size}, size.X >= 2 && size.Y >= 2
		}
	}
	return desktopOutput{}, false
}

type dxgiObject struct{ vt *[13]uintptr }

//go:uintptrescapes
func dxgiCall(obj *dxgiObject, slot int, args ...uintptr) bool {
	hr, _, _ := syscall.SyscallN(obj.vt[slot], append([]uintptr{uintptr(unsafe.Pointer(obj))}, args...)...)
	return int32(hr) >= 0
}
