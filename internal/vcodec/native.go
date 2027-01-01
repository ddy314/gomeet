package vcodec

import (
	"bytes"
	"context"
	"errors"
	"image"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/ebitengine/purego"
)

// Each instance runs on one decoder/encoder goroutine. Values crossing
// the ABI are fixed-width scalars or buffers borrowed for one call.
type mediaAPI struct {
	decoder func(int32) uintptr
	decode  func(uintptr, *byte, int32, *int32) int32
	pixels  func(uintptr, *byte, int32, int32) int32
	encoder func(int32, int32, int32, int32, int32) uintptr
	encode  func(uintptr, *byte, int32, int32, int32, int32, int32, *byte, int32) int32
	close   func(uintptr)
	export  func(uintptr, *uint64) uintptr
	unmap   func(uintptr)
}

func loadBindings(name string, symbols map[string]any) bool {
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	h, err := mediaLibrary(filepath.Join(filepath.Dir(exe), name))
	if err != nil {
		return false
	}
	for sym, fn := range symbols {
		ptr, err := mediaSymbol(h, "gm_"+sym)
		if err != nil || ptr == 0 {
			return false
		}
		purego.RegisterFunc(fn, ptr)
	}
	return true
}

var loadMedia = sync.OnceValue(func() *mediaAPI {
	a := new(mediaAPI)
	symbols := map[string]any{"decoder": &a.decoder, "decode": &a.decode, "pixels": &a.pixels, "close": &a.close, "encoder": &a.encoder, "encode": &a.encode}
	if runtime.GOOS == "linux" {
		symbols["export"] = &a.export
		symbols["unmap"] = &a.unmap
	}
	if !loadBindings("gomeet-media", symbols) {
		return nil
	}
	return a
})

func nativeMedia() *mediaAPI {
	if os.Getenv("GOMEET_MEDIA") == "cli" {
		return nil
	}
	return loadMedia()
}

func (a *mediaAPI) decodeVideo(ctx context.Context, in <-chan []byte, emit func(*NV12)) error {
	var handle uintptr
	defer func() {
		if handle != 0 {
			a.close(handle)
		}
	}()
	modes := decoderOrder()
	free := make(chan []byte, 3)
	waitKey := false
	for {
		var unit []byte
		select {
		case <-ctx.Done():
			return ctx.Err()
		case b, ok := <-in:
			if !ok {
				return nil
			}
			unit = b
		}
		if len(unit) == 0 || len(unit) > maxUnit {
			if handle != 0 {
				a.close(handle)
				handle = 0
			}
			free = make(chan []byte, 3)
			waitKey = true
			continue
		}
		key := len(sequenceParams(unit)) > 0
		if waitKey && !key {
			continue
		}
		waitKey = false
		for {
			if handle == 0 {
				var mode int32
				switch modes[0] {
				case "cuda":
					mode = 1
				case "vaapi":
					mode = 2
				case "d3d11va":
					mode = 3
				}
				handle = a.decoder(mode)
				if handle == 0 {
					if len(modes) == 1 {
						return errors.New("native decoder unavailable")
					}
					modes = modes[1:]
					continue
				}
			}
			var size [2]int32
			n := a.decode(handle, &unit[0], int32(len(unit)), &size[0])
			if n == 0 {
				break
			}
			if n > 0 && size[0] >= 2 && size[1] >= 2 && int64(size[0])*int64(size[1]) <= 9437184 {
				w, h := int(size[0])&^1, int(size[1])&^1
				if w > maxWidth || h > maxHeight {
					o := (Options{Width: maxWidth, Height: maxHeight}).FitDesktop(image.Pt(w, h))
					w, h = o.Width, o.Height
				}
				var buf []byte
				select {
				case buf = <-free:
				default:
				}
				y := w * h
				total := y + y/2
				if cap(buf) < total+64 {
					buf = make([]byte, total+64)
				}
				buf = buf[:total]
				if a.pixels(handle, &buf[0], int32(w), int32(h)) == 0 {
					f := &NV12{Width: w, Height: h, Decoder: modes[0], Y: buf[:y:y], UV: buf[y:], pixels: buf, free: free}
					f.refs.Store(1)
					emit(f)
					break
				}
			}
			a.close(handle)
			handle = 0
			if len(modes) > 1 {
				modes = modes[1:]
				if key {
					continue
				}
			}
			// An invalid packet must not end the track. Wait for fresh headers.
			waitKey = true
			break
		}
	}
}

func (a *mediaAPI) encodeFrames(ctx context.Context, o Options, frames <-chan *image.RGBA, emit func([]byte)) error {
	var handle uintptr
	defer func() {
		if handle != 0 {
			a.close(handle)
		}
	}()
	modes := []int32{1, 2, 0}
	if runtime.GOOS == "windows" {
		modes = []int32{1, 3, 0}
	}
	switch o.Encoder {
	case "openh264":
		modes = []int32{0}
	case "h264_nvenc":
		modes = []int32{1, 0}
	case "h264_vaapi":
		modes = []int32{2, 0}
	}
	updates, stop := ListenControl(ctx)
	defer stop()
	var last *image.RGBA
	var active image.Point
	buf := make([]byte, 4<<20)
	var idr time.Time
	force := true
	var skipped int
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case update := <-updates:
			if update.Bitrate > 0 {
				o.Bitrate = update.Bitrate
			}
			force = force || update.Key
			// Refresh an idle desktop without waiting for the next mouse move.
			if !force || last == nil {
				continue
			}
		case img, ok := <-frames:
			if !ok {
				return ctx.Err()
			}
			if img == nil || img.Rect.Empty() {
				continue
			}
			last = img
		}
		w, h := last.Rect.Dx(), last.Rect.Dy()
		if w < 2 || h < 2 || w > 16384 || h > 16384 || last.Stride < w*4 || last.Stride > 1<<24 || len(last.Pix) < (h-1)*last.Stride+w*4 {
			return errors.New("invalid capture buffer")
		}
		output := o.FitDesktop(last.Rect.Size())
		size := image.Pt(output.Width, output.Height)
		if handle != 0 && active != size {
			a.close(handle)
			handle = 0
		}
		for {
			if len(modes) == 0 {
				return errors.New("no working native encoder")
			}
			if handle == 0 {
				handle = a.encoder(modes[0], int32(size.X), int32(size.Y), int32(o.FPS), int32(o.Bitrate))
				if handle == 0 {
					modes = modes[1:]
					continue
				}
				active = size
				force = true
				skipped = 0
			}
			var key int32
			if force || time.Since(idr) >= time.Duration(o.keyInterval())*time.Second {
				key = 1
			}
			n := a.encode(handle, &last.Pix[0], int32(w), int32(h), int32(last.Stride), int32(o.Bitrate), key, &buf[0], int32(len(buf)))
			if n == 0 && skipped < 5 {
				skipped++
				break
			}
			if n > 0 && int(n) <= len(buf) {
				// The encoder already gives us complete AUs. Supply an AUD for the
				// same framing as our transport and compatibility decoders.
				unit := buf[:n]
				if !bytes.HasPrefix(unit, []byte{0, 0, 0, 1, 9}) {
					b := make([]byte, 6+len(unit))
					copy(b, []byte{0, 0, 0, 1, 9, 0xf0})
					copy(b[6:], unit)
					unit = b
				} else {
					unit = bytes.Clone(unit)
				}
				refresh := independentUnit(unit)
				if refresh {
					force = false
				}
				if !force {
					skipped = 0
					emit(unit)
					// A slow send must not immediately force another refresh.
					if refresh {
						idr = time.Now()
					}
					break
				}
			}
			a.close(handle)
			handle = 0
			if n != -2 {
				modes = modes[1:]
			}
		}
	}
}
