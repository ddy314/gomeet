//go:build amd64

package vcodec

import (
	"bytes"
	"context"
	"image"
	"testing"
	"unsafe"
)

func TestDXGICaptureControl(t *testing.T) {
	// Fake the ABI. Tests never duplicate the machine's real desktop.
	var control Control
	ctx, cancel := context.WithCancel(WithControl(t.Context(), &control))
	defer cancel()
	unit := []byte{0, 0, 1, 9, 0, 0, 1, 7, 0, 0, 1, 8, 0, 0, 1, 5, 1}
	n, closed := 0, false
	api := dxgiAPI{
		open: func(idx, sw, sh, w, h, fps, rate uint32) uintptr {
			if idx != 2 || sw != 2560 || sh != 1600 || w != 1728 || h != 1080 || fps != 60 || rate != 4600000 {
				t.Fatal("selected output or aspect ratio changed")
			}
			return 41
		},
		read: func(handle uintptr, out *byte, cap, rate uint32, key int32) int32 {
			if handle != 41 || key != 1 || (n == 1 && rate != 1800000) {
				t.Fatal("lost IDR or bitrate control")
			}
			n++
			unit[len(unit)-1] = byte(n)
			copy(unsafe.Slice(out, cap), unit)
			return int32(len(unit))
		},
		close: func(uintptr) { closed = true },
	}
	size := image.Pt(2560, 1600)
	o := Options{Width: 1920, Height: 1080, FPS: 60, Bitrate: 4600000}
	var first []byte
	err := api.encode(ctx, o.FitDesktop(size), 2, size, func(next []byte) {
		switch n {
		case 1:
			first = next
			if !control.Apply(Update{Bitrate: 1800000, Key: true}) {
				t.Fatal("inactive control")
			}
		case 2:
			if bytes.Equal(first, next) {
				t.Fatal("overwrote emitted packet")
			}
			cancel()
		default:
			t.Fatal("encoder outlived cancellation")
		}
	})
	if err != context.Canceled || !closed || n != 2 || control.Apply(Update{Key: true}) {
		t.Fatal("capture worker did not shut down")
	}
}
