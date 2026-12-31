package vcodec

import (
	"context"
	"image"
	"testing"
	"unsafe"
)

func TestNativeCameraContract(t *testing.T) {
	// No camera or native DLL needed. Simulate a slow consumer and a
	// driver failure after a complete frame.
	var calls, closes int
	api := cameraAPI{
		open: func(w, h, fps uint32, shape *uint32) uintptr {
			dims := unsafe.Slice(shape, 2)
			dims[0], dims[1] = w, h
			return 17
		},
		read: func(handle uintptr, dst *byte, n uint32) int32 {
			if handle != 17 || n != 8*4*4 {
				t.Fatal("incorrect read buffer")
			}
			calls++
			switch calls {
			case 1:
				return 0
			case 2:
				*dst = 77
				return 1
			default:
				return -1
			}
		},
		close: func(h uintptr) { closes++ },
	}
	o := Options{Width: 8, Height: 4, FPS: 30}
	frames := make(chan *image.RGBA, 1)
	frames <- image.NewRGBA(image.Rect(0, 0, 8, 4))
	if api.capture(t.Context(), o, frames) == nil || closes != 1 || len(frames) != 1 || (<-frames).Pix[0] != 77 {
		t.Fatal("capture did not retain latest frame or release failed device")
	}
	ctx, stop := context.WithCancel(t.Context())
	stop()
	if api.capture(ctx, o, frames) != context.Canceled || closes != 1 {
		t.Fatal("opened cancelled camera")
	}
	o.CameraDevice = "only-this-device"
	if EncodeNativeCamera(t.Context(), o, nil) == nil {
		t.Fatal("named DirectShow device ignored")
	}
}
