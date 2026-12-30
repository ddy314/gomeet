//go:build windows && (amd64 || arm64)

package desktop

import (
	"os"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// Duplicating an NT handle does not mean the viewer's GPU can sample it.
// Probe once per stream on the GoMeet side, before selecting the texture.
// No CPU readback. This device is released before normal playback.
func canSampleTexture(handle windows.Handle) bool {
	create := windows.NewLazySystemDLL("d3d11.dll").NewProc("D3D11CreateDevice")
	if create.Find() != nil {
		return false
	}
	adapter := viewerAdapter()
	driver := uintptr(1) // D3D_DRIVER_TYPE_HARDWARE
	if adapter != nil {
		defer adapter.call(2)
		driver = 0 // D3D_DRIVER_TYPE_UNKNOWN with an explicit adapter
	}
	var dev, dev1, tex, view *gpuObject
	hr, _, _ := create.Call(uintptr(unsafe.Pointer(adapter)), driver, 0, 0x20, 0, 0, 7, uintptr(unsafe.Pointer(&dev)), 0, 0)
	if int32(hr) < 0 || dev == nil {
		return false
	}
	defer dev.call(2)
	deviceID := windows.GUID{Data1: 0xa04bfb29, Data2: 0x08ef, Data3: 0x43d6, Data4: [8]byte{0xa4, 0x9c, 0xa9, 0xbd, 0xbd, 0xcb, 0xe6, 0x86}}
	textureID := windows.GUID{Data1: 0x6f15aaf2, Data2: 0xd208, Data3: 0x4e89, Data4: [8]byte{0x9a, 0xb4, 0x48, 0x95, 0x35, 0xd3, 0x4f, 0x9c}}
	if !dev.call(0, uintptr(unsafe.Pointer(&deviceID)), uintptr(unsafe.Pointer(&dev1))) {
		return false
	}
	defer dev1.call(2)
	// ID3D11Device1::OpenSharedResource1, ID3D11Device::CreateShaderResourceView
	if !dev1.call(48, uintptr(handle), uintptr(unsafe.Pointer(&textureID)), uintptr(unsafe.Pointer(&tex))) {
		return false
	}
	defer tex.call(2)
	if !dev.call(7, uintptr(unsafe.Pointer(tex)), 0, uintptr(unsafe.Pointer(&view))) {
		return false
	}
	view.call(2)
	return true
}

// Match MyGo's preference for the primary display unless Windows has a
// per-application GPU preference. Those settings can differ for two EXEs.
func viewerAdapter() *gpuObject {
	if key, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\DirectX\UserGpuPreferences`, registry.QUERY_VALUE); err == nil {
		exe, _ := os.Executable()
		settings, _, _ := key.GetStringValue(exe)
		key.Close()
		for item := range strings.SplitSeq(settings, ";") {
			if choice, ok := strings.CutPrefix(strings.TrimSpace(item), "GpuPreference="); ok && choice != "" && choice != "0" {
				return nil
			}
		}
	}
	create := windows.NewLazySystemDLL("dxgi.dll").NewProc("CreateDXGIFactory1")
	if create.Find() != nil {
		return nil
	}
	iid := windows.GUID{Data1: 0x770aae78, Data2: 0xf26f, Data3: 0x4dba, Data4: [8]byte{0xa8, 0x29, 0x25, 0x3c, 0x83, 0xd1, 0xb3, 0x87}}
	var factory *gpuObject
	hr, _, _ := create.Call(uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&factory)))
	if int32(hr) < 0 || factory == nil {
		return nil
	}
	defer factory.call(2)
	for i := uintptr(0); ; i++ {
		var adapter *gpuObject
		if !factory.call(12, i, uintptr(unsafe.Pointer(&adapter))) {
			return nil
		}
		for j := uintptr(0); ; j++ {
			var out *gpuObject
			if !adapter.call(7, j, uintptr(unsafe.Pointer(&out))) {
				break
			}
			var d struct {
				name               [32]uint16
				bounds             windows.Rect
				attached, rotation uint32
				monitor            uintptr
			}
			ok := out.call(7, uintptr(unsafe.Pointer(&d)))
			out.call(2)
			if ok && d.attached != 0 && d.bounds.Left == 0 && d.bounds.Top == 0 {
				return adapter
			}
		}
		adapter.call(2)
	}
}

type gpuObject struct{ vt *[49]uintptr }

//go:uintptrescapes
func (g *gpuObject) call(slot int, args ...uintptr) bool {
	hr, _, _ := syscall.SyscallN(g.vt[slot], append([]uintptr{uintptr(unsafe.Pointer(g))}, args...)...)
	return int32(hr) >= 0
}
