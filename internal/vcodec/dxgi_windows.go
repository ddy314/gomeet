//go:build windows && amd64

package vcodec

import (
	"bytes"
	"context"
	"errors"
	"image"
	"runtime"
	"sync"
	"time"
)

type dxgiAPI struct {
	open  func(uint32, uint32, uint32, uint32, uint32, uint32, uint32) uintptr
	read  func(uintptr, *byte, uint32, uint32, int32) int32
	close func(uintptr)
}

var loadDXGI = sync.OnceValue(func() *dxgiAPI {
	a := new(dxgiAPI)
	if !loadBindings("gomeet-dxgi", map[string]any{
		"dxgi_open_v1": &a.open, "dxgi_read_v1": &a.read, "dxgi_close_v1": &a.close,
	}) {
		return nil
	}
	return a
})

func encodeDXGI(ctx context.Context, o Options, outputIndex int, size image.Point, emit func([]byte)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := o.normalize(); err != nil {
		return err
	}
	if o.Camera || (o.Encoder != "auto" && o.Encoder != "h264_nvenc") || outputIndex < 0 || outputIndex > 63 ||
		size.X < 2 || size.X > 16384 || size.Y < 2 || size.Y > 16384 {
		return errors.New("unsupported DXGI source")
	}
	api := loadDXGI()
	if api == nil {
		return errors.New("native DXGI encoder unavailable")
	}
	return api.encode(ctx, o.FitDesktop(size), outputIndex, size, emit)
}

// The native side holds one GPU copy of the last desktop to handle IDR
// requests even when DuplicateOutput reports no new presentation.
func (a *dxgiAPI) encode(ctx context.Context, o Options, index int, size image.Point, emit func([]byte)) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	h := a.open(uint32(index), uint32(size.X), uint32(size.Y), uint32(o.Width), uint32(o.Height), uint32(o.FPS), uint32(o.Bitrate))
	if h == 0 {
		return errors.New("cannot duplicate selected output with NVENC")
	}
	defer a.close(h)
	updates, stop := ListenControl(ctx)
	defer stop()
	tick := time.NewTicker(time.Second / time.Duration(o.FPS))
	defer tick.Stop()
	data := make([]byte, 4<<20)
	start := time.Now()
	var lastKey time.Time
	var rate uint32
	force := true
	for ctx.Err() == nil {
		if lastKey.IsZero() && time.Since(start) > 4*time.Second {
			return errors.New("DXGI first frame timed out")
		}
		var key int32
		if force || time.Since(lastKey) >= time.Duration(o.keyInterval())*time.Second {
			key = 1
		}
		n := a.read(h, &data[0], uint32(len(data)), rate, key)
		rate = 0
		if n < 0 || n > int32(len(data)) {
			return errors.New("DXGI capture or NVENC failed")
		}
		if n > 0 {
			if key != 0 && !independentUnit(data[:n]) {
				return errors.New("missing NVENC recovery headers")
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			emit(bytes.Clone(data[:n]))
			if key != 0 {
				lastKey = time.Now()
				force = false
			}
		}
		var update Update
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
			// A slow GPU can leave both inputs ready. Never let a pending
			// bitrate reduction or recovery IDR lose to a capture tick.
			select {
			case update = <-updates:
			default:
			}
		case update = <-updates:
		}
		if update.Bitrate > 0 && update.Bitrate <= 250000000 {
			rate = uint32(update.Bitrate)
		}
		force = force || update.Key
	}
	return ctx.Err()
}
