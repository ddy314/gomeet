package vcodec

import (
	"context"
	"errors"
	"image"
	"runtime"
	"sync"
	"time"
)

type cameraAPI struct {
	open  func(uint32, uint32, uint32, *uint32) uintptr
	read  func(uintptr, *byte, uint32) int32
	close func(uintptr)
}

var loadCamera = sync.OnceValue(func() *cameraAPI {
	a := new(cameraAPI)
	if !loadBindings("gomeet-camera", map[string]any{
		"camera_open_v1": &a.open, "camera_read_v1": &a.read, "camera_close_v1": &a.close,
	}) {
		return nil
	}
	return a
})

// EncodeNativeCamera captures only the default camera. An explicit DirectShow
// device must never be replaced with another camera by the native backend.
func EncodeNativeCamera(ctx context.Context, o Options, emit func([]byte)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if o.CameraDevice != "" {
		return errors.New("named cameras require DirectShow")
	}
	if err := o.normalize(); err != nil {
		return err
	}
	a := loadCamera()
	if a == nil {
		return errors.New("Media Foundation camera unavailable")
	}
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	frames := make(chan *image.RGBA, 1)
	done := make(chan error, 1)
	go func() {
		defer close(frames)
		done <- a.capture(child, o, frames)
	}()
	o.Camera = false
	err := Encode(child, o, frames, emit)
	cancel()
	select {
	case cause := <-done:
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return err
		}
		return cause
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(2 * time.Second):
		return errors.New("Media Foundation camera shutdown timed out")
	}
}

func (a *cameraAPI) capture(ctx context.Context, o Options, frames chan *image.RGBA) error {
	// COM activation, reads and shutdown stay on one MTA thread.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var shape [2]uint32
	h := a.open(uint32(o.Width), uint32(o.Height), uint32(o.FPS), &shape[0])
	if h == 0 {
		return errors.New("could not open Media Foundation camera")
	}
	defer a.close(h)
	if shape[0] < 2 || shape[1] < 2 || shape[0] > maxWidth || shape[1] > maxHeight {
		return errors.New("invalid camera geometry")
	}
	bounds := image.Rect(0, 0, int(shape[0]), int(shape[1]))
	period := time.Second / time.Duration(o.FPS)
	var next time.Time
	last := time.Now()
	var frame *image.RGBA
	for ctx.Err() == nil {
		if frame == nil {
			frame = image.NewRGBA(bounds)
		}
		status := a.read(h, &frame.Pix[0], uint32(len(frame.Pix)))
		if status < 0 {
			return errors.New("Media Foundation camera read failed")
		}
		now := time.Now()
		if status == 0 {
			if now.Sub(last) > 4*time.Second {
				return errors.New("Media Foundation camera stalled")
			}
			continue
		}
		last = now
		if now.Add(2 * time.Millisecond).Before(next) {
			continue
		}
		if next.IsZero() || now.Sub(next) >= period {
			next = now
		}
		next = next.Add(period)
		// The encoder owns consumed frames. Reuse only a stale frame that
		// the capture worker itself removed from the single-slot queue.
		var spare *image.RGBA
		select {
		case spare = <-frames:
		default:
		}
		frames <- frame
		frame = spare
	}
	return ctx.Err()
}
