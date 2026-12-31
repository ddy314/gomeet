//go:build linux

package vcodec

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/draw"
	"image/jpeg"
	"sync"
	"time"
)

// Raw V4L2 is independent of GStreamer. It shares GoMeet's screen-frame
// encoder in installations where the camera plugins are not available.
type nativeCamera struct {
	open  func(string, *uint32, *uint32, uint32) uintptr
	read  func(uintptr, *byte, uint32) int32
	close func(uintptr)
}

var loadCamera = sync.OnceValue(func() *nativeCamera {
	c := &nativeCamera{}
	if !loadBindings("libgomeet-v4l2", map[string]any{
		"cam_open": &c.open, "cam_read": &c.read, "cam_close": &c.close,
	}) {
		return nil
	}
	return c
})

func cameraJPEG(frame *image.RGBA, n int) bool {
	b := bytes.NewReader(frame.Pix[:n])
	cfg, err := jpeg.DecodeConfig(b)
	if err != nil || cfg.Width != frame.Rect.Dx() || cfg.Height != frame.Rect.Dy() {
		return false
	}
	b.Reset(frame.Pix[:n])
	img, err := jpeg.Decode(b)
	if err != nil {
		return false
	}
	draw.Draw(frame, frame.Rect, img, img.Bounds().Min, draw.Src)
	return true
}

func encodeV4L2(ctx context.Context, dev string, o Options, emit func([]byte)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c := loadCamera()
	if c == nil {
		return errors.New("native camera capture unavailable")
	}
	w, h := uint32(o.Width), uint32(o.Height)
	handle := c.open(dev, &w, &h, uint32(o.FPS))
	if handle == 0 {
		return errors.New("unable to open V4L2 camera")
	}
	defer c.close(handle)
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	frames := make(chan *image.RGBA, 1)
	o.Camera = false
	done := make(chan error, 1)
	go func() { done <- Encode(child, o, frames, emit); cancel() }()
	bounds := image.Rect(0, 0, int(w), int(h))
	var frame *image.RGBA
	var next time.Time
	period := time.Second / time.Duration(o.FPS)
	deadline := time.Now().Add(4 * time.Second)
	for child.Err() == nil && time.Now().Before(deadline) {
		if frame == nil {
			frame = image.NewRGBA(bounds)
		}
		n := c.read(handle, &frame.Pix[0], uint32(len(frame.Pix)))
		if n < 0 {
			break
		}
		now := time.Now()
		if n == 0 || now.Before(next) {
			continue
		}
		if n != 1 && !cameraJPEG(frame, int(n)) {
			continue
		}
		if now.Sub(next) > period {
			next = now
		}
		next = next.Add(period)
		deadline = now.Add(4 * time.Second)
		select {
		case <-frames:
		default:
		}
		frames <- frame
		frame = nil
	}
	cancel()
	close(frames)
	err := <-done
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil && err != context.Canceled {
		return err
	}
	return errors.New("V4L2 camera stopped delivering frames")
}
