//go:build windows

package loopback

import (
	"context"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Stream captures playback from other processes on Windows 11. Never
// fall back to endpoint loopback: that would retransmit the call itself.
func Stream(ctx context.Context, emit func([]float32)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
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
	client, err := activateProcessLoopback(ctx)
	if err != nil {
		return err
	}
	defer client.release()

	// Shared event-driven capture. Request stereo PCM16 at 48 kHz
	// directly since process loopback has no physical mix format.
	const (
		loopback       = 0x00020000
		eventCallback  = 0x00040000
		autoConvertPCM = 0x80000000
	)
	format := struct {
		tag, channels           uint16
		rate, bytesPerSecond    uint32
		blockAlign, bits, extra uint16
	}{1, 2, 48000, 48000 * 4, 4, 16, 0}
	const flags = loopback | eventCallback | autoConvertPCM
	if runtime.GOARCH == "386" {
		// Both REFERENCE_TIME arguments occupy two stack slots.
		err = client.call("Initialize", 3, 0, flags, 0, 0, 0, 0, uintptr(unsafe.Pointer(&format)), 0)
	} else {
		err = client.call("Initialize", 3, 0, flags, 0, 0, uintptr(unsafe.Pointer(&format)), 0)
	}
	if err != nil {
		return err
	}
	var capture *comObject
	if err := client.call("GetService(IAudioCaptureClient)", 14, uintptr(unsafe.Pointer(&iidCapture)), uintptr(unsafe.Pointer(&capture))); err != nil {
		return err
	}
	defer capture.release()
	if err := client.call("SetEventHandle", 13, uintptr(event)); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := client.call("Start", 10); err != nil {
		return err
	}
	defer client.call("Stop", 11)
	return readPackets(ctx, event, capture, emit)
}

func readPackets(ctx context.Context, event windows.Handle, capture *comObject, emit func([]float32)) error {
	var data *int16
	var frames, flags uint32
	buf := make([]float32, 960)
	for ctx.Err() == nil {
		status, err := windows.WaitForSingleObject(event, 40)
		if err != nil {
			return err
		}
		if status == uint32(windows.WAIT_TIMEOUT) {
			continue
		}
		for ctx.Err() == nil {
			frames = 0
			err := capture.call("GetBuffer", 3, uintptr(unsafe.Pointer(&data)), uintptr(unsafe.Pointer(&frames)), uintptr(unsafe.Pointer(&flags)), 0, 0)
			if err != nil {
				return err
			}
			if frames == 0 { // AUDCLNT_S_BUFFER_EMPTY
				break
			}
			if int(frames) > cap(buf) {
				buf = make([]float32, frames)
			}
			buf = buf[:frames]
			const silent = 2
			if flags&silent != 0 || data == nil {
				clear(buf)
			} else {
				downmix(buf, unsafe.Slice(data, 2*int(frames)))
			}
			if err := capture.call("ReleaseBuffer", 4, uintptr(frames)); err != nil {
				return err
			}
			emit(buf)
		}
	}
	return ctx.Err()
}

func downmix(dst []float32, stereo []int16) {
	for i := range dst {
		dst[i] = (float32(stereo[i*2]) + float32(stereo[i*2+1])) / 65536
	}
}
