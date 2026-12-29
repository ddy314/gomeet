//go:build windows

package loopback

import (
	"context"
	"os"
	"runtime"
	"slices"
	"syscall"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestProcessExclusion(t *testing.T) {
	a := newActivation()
	defer a.release()
	if a.params != (processParams{1, uint32(os.Getpid()), 1}) || a.blob.vt != 65 || a.blob.size != 12 || a.blob.data != &a.params {
		t.Fatal("expected a VT_BLOB excluding the current process tree")
	}
	word := unsafe.Sizeof(uintptr(0))
	if unsafe.Sizeof(a.blob) != 8+2*word || unsafe.Offsetof(a.blob.data) != 8+word {
		t.Fatal("unexpected PROPVARIANT layout")
	}
	// Simulate COM holding the handler while activation is outstanding.
	var out *activation
	hr, _, _ := syscall.SyscallN(a.vtable[0], uintptr(unsafe.Pointer(a)), uintptr(unsafe.Pointer(&iidCompletion)), uintptr(unsafe.Pointer(&out)))
	if hr != 0 || out != a || a.refs.Load() != 2 {
		t.Fatal("completion handler QueryInterface failed")
	}
	runtime.GC()
	syscall.SyscallN(a.vtable[3], uintptr(unsafe.Pointer(out)), 0)
	syscall.SyscallN(a.vtable[2], uintptr(unsafe.Pointer(out)))
	select {
	case <-a.done:
	default:
		t.Fatal("activation was not signaled")
	}
	if a.refs.Load() != 1 {
		t.Fatal("unbalanced handler reference count")
	}
}

// Simulate a WASAPI event containing stereo PCM followed by silence.
// No audio devices or audio services are opened.
func TestPacketReader(t *testing.T) {
	event, err := windows.CreateEvent(nil, 0, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(event)
	input := []int16{-32768, -32768, 1000, -1000, 16384, 16384}
	want := [][]float32{{-1, 0, .5}, {0, 0, 0}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	n, released := 0, 0
	var table [15]uintptr
	table[3] = windows.NewCallback(func(_ *comObject, data **int16, frames, flags *uint32, _, _ uintptr) uintptr {
		*data = &input[0]
		*frames = 3
		*flags = uint32(n) * 2
		return 0
	})
	table[4] = windows.NewCallback(func(_ *comObject, frames uintptr) uintptr {
		released += int(frames)
		return 0
	})
	err = readPackets(ctx, event, &comObject{&table}, func(samples []float32) {
		if released != (n+1)*3 || !slices.Equal(want[n], samples) {
			t.Fatalf("packet %d with %d released frames: %v", n, released, samples)
		}
		n++
		if n == len(want) {
			cancel()
		}
	})
	if err != context.Canceled || n != 2 {
		t.Fatalf("got %d packets, error %v", n, err)
	}
}
