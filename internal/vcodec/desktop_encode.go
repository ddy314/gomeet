package vcodec

import (
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"os"
	"runtime"
	"time"
)

// EncodeDesktop captures one DXGI output on adapter 0. The caller resolves
// the selected monitor to that adapter's output index and owns fallback.
// No raw desktop frames cross the process boundary on this path.
func EncodeDesktop(ctx context.Context, o Options, outputIndex int, size image.Point, emit func([]byte)) error {
	if err := o.normalize(); err != nil {
		return err
	}
	if runtime.GOOS != "windows" || o.Camera || outputIndex < 0 || size.X < 2 || size.Y < 2 {
		return errors.New("invalid DXGI desktop source")
	}
	if os.Getenv("GOMEET_MEDIA") != "cli" && (o.Encoder == "auto" || o.Encoder == "h264_nvenc") {
		if err := encodeDXGI(ctx, o, outputIndex, size, emit); err == nil || ctx.Err() != nil {
			return err
		}
	}
	if nativeMedia() != nil && o.Encoder == "auto" {
		// Keep capture inside the client via Windows Graphics Capture.
		return errors.New("use native Windows capture")
	}
	path := Path()
	if path == "" {
		return errors.New("ffmpeg not found")
	}
	encoders := []string{o.Encoder}
	switch o.Encoder {
	case "", "auto":
		encoders = []string{"h264_nvenc", "h264_amf", "h264_qsv"}
	case "h264_nvenc", "h264_amf", "h264_qsv":
	default:
		return errors.New("encoder does not support D3D11 capture")
	}

	child, cancel := context.WithCancel(ctx)
	defer cancel()
	// One budget across all drivers, disarmed after the first access unit.
	timer := time.AfterFunc(4*time.Second, cancel)
	defer timer.Stop()
	var last error
	for _, name := range encoders {
		o.Encoder = name
		sent := false
		last = run(child, path, desktopArgs(o, outputIndex, size), nil, func(r io.Reader) error {
			return readUnits(r, func(data []byte) {
				if !sent {
					if !independentUnit(data) {
						return
					}
					timer.Stop()
					sent = true
				}
				emit(data)
			})
		})
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if child.Err() != nil {
			return errors.New("DXGI desktop startup timed out")
		}
		if sent {
			if last == nil {
				return io.ErrUnexpectedEOF
			}
			return last
		}
	}
	if last == nil {
		return errors.New("DXGI capture produced no frames")
	}
	return last
}

func desktopArgs(o Options, index int, size image.Point) []string {
	// Use filter_complex so ddagrab receives the selected hardware device.
	// A separate lavfi demuxer would create its own D3D11 device.
	graph := fmt.Sprintf("ddagrab=output_idx=%d:framerate=%d:output_fmt=bgra", index, o.FPS)
	fitted := o.FitDesktop(size)
	w, h := fitted.Width, fitted.Height
	if o.Encoder == "h264_qsv" {
		graph += fmt.Sprintf(",hwmap=derive_device=qsv:mode=read+direct,scale_qsv=w=%d:h=%d:format=nv12", w, h)
	} else if size != image.Pt(w, h) {
		graph += fmt.Sprintf(",scale_d3d11=width=%d:height=%d:format=nv12", w, h)
	}
	graph += ",setsar=1[desktop]"
	args := []string{"-loglevel", "error", "-init_hw_device", "d3d11va=screen:0", "-filter_hw_device", "screen",
		"-filter_complex", graph, "-map", "[desktop]"}
	return append(args, o.codecArgs()...)
}

// FitDesktop preserves a monitor's aspect ratio when a hardware graph
// requires fixed caps. The portal's logical size is only a ratio hint.
func (o Options) FitDesktop(size image.Point) Options {
	if size.X < 2 || size.Y < 2 || size.X > 65536 || size.Y > 65536 {
		return o
	}
	w, h := o.Width, o.Height
	if size.X*h > size.Y*w {
		h = max(2, (w*size.Y/size.X)&^1)
	} else {
		w = max(2, (h*size.X/size.Y)&^1)
	}
	o.Width, o.Height = w, h
	return o
}
