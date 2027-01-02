//go:build linux

package vcodec

import (
	"context"
	"errors"
	"io"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
	"unsafe"
)

type nativeGST struct {
	pipewire bool
	counts   func(uintptr, *uint32)
	update   func(uintptr, uint32, int32) int32
	init     func() int32
	open     func(string) uintptr
	pull     func(uintptr, *unsafe.Pointer) int32
	close    func(uintptr)
}

var loadGST = sync.OnceValue(func() *nativeGST {
	g := &nativeGST{}
	if !loadBindings("libgomeet-gst", map[string]any{
		"gst_init": &g.init, "gst_update": &g.update, "gst_open": &g.open,
		"gst_pull": &g.pull, "gst_close": &g.close,
	}) {
		return nil
	}
	// Older packaged libraries still support capture without counters.
	loadBindings("libgomeet-gst", map[string]any{"gst_counts": &g.counts})
	status := g.init()
	g.pipewire = status == 2
	if status == 0 {
		return nil
	}
	return g
})

func probeNativeGST(ctx context.Context, pref string) *PipeWireEncoder {
	if os.Getenv("GOMEET_MEDIA") == "cli" {
		return nil
	}
	g := loadGST()
	if g == nil || !g.pipewire {
		return nil
	}
	return g.probe(ctx, pref)
}

func (g *nativeGST) probe(ctx context.Context, pref string) *PipeWireEncoder {
	// Probe streams must not receive control messages meant for the live encoder.
	probe, cancel := context.WithTimeout(WithControl(ctx, nil), 4*time.Second)
	defer cancel()
	for _, mode := range []string{"va", "cuda", "software"} {
		if pref != "auto" && !(pref == "h264_nvenc" && mode == "cuda") && !(pref == "h264_vaapi" && mode == "va") {
			continue
		}
		o := Options{Width: 640, Height: 360, FPS: 30, Bitrate: 1200000}
		src := "videotestsrc num-buffers=3 pattern=black ! video/x-raw,format=BGRx,width=800,height=450,framerate=30/1 ! "
		count := 0
		valid := true
		err := g.run(probe, src, o, mode, 2, time.Second, func(unit []byte) {
			count++
			if count != 2 && !independentUnit(unit) {
				valid = false
			}
		})
		if err == nil && count == 3 && valid {
			return &PipeWireEncoder{native: g, backend: mode}
		}
	}
	return nil
}

func (g *nativeGST) run(ctx context.Context, src string, o Options, mode string, gop int, startup time.Duration, emit func([]byte)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	args := gstEncoderChain(o, mode, gop)
	pipeline := src + strings.Join(args, " ") + " appsink name=output max-buffers=2 sync=false enable-last-sample=false"
	h := g.open(pipeline)
	if h == 0 {
		return errors.New("GStreamer encoder unavailable")
	}
	defer g.close(h)
	var meter *CaptureMeter
	var prev [4]uint32
	if ctl, _ := ctx.Value(controlKey{}).(*Control); ctl != nil && ctl.Capture != nil && g.counts != nil && !o.Camera {
		meter = ctl.Capture
		meter.mode.Store(&mode)
		defer meter.mode.Store(nil)
	}
	var updates <-chan Update
	if g.update(h, 0, 0) != 0 {
		var stop func()
		updates, stop = ListenControl(ctx)
		defer stop()
	}
	first := true
	deadline := time.Now().Add(startup)
	var data unsafe.Pointer
	for ctx.Err() == nil {
		select {
		case u := <-updates:
			var key int32
			if u.Key {
				key = 1
			}
			rate := u.Bitrate
			if mode != "software" {
				rate /= 1000
			}
			if g.update(h, uint32(rate), key) == 0 {
				return errors.New("GStreamer refused encoder control")
			}
		default:
		}
		n := g.pull(h, &data)
		if meter != nil {
			var counts [4]uint32
			g.counts(h, &counts[0])
			for i, v := range counts {
				meter.counts[i].Add(int64(v - prev[i]))
			}
			prev = counts
		}
		switch {
		case n == 0:
			if first && time.Now().After(deadline) {
				return context.DeadlineExceeded
			}
			continue
		case n == -1 && !first:
			return nil
		case n <= 0 || n > maxUnit || data == nil:
			return io.ErrUnexpectedEOF
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		unit := unsafe.Slice((*byte)(data), int(n))
		if first && !independentUnit(unit) {
			return errors.New("missing H.264 startup headers")
		}
		first = false
		// Only the compressed AU crosses into Go. Downstream may queue it
		// after GStreamer has recycled the original buffer.
		emit(append([]byte(nil), unit...))
	}
	return ctx.Err()
}

var videoDevice = regexp.MustCompile(`^/dev/video[0-9]+$`)

// EncodeNativeCamera only interpolates a validated V4L2 path. Camera
// selection must never be interpreted as a GStreamer pipeline.
func EncodeNativeCamera(ctx context.Context, o Options, emit func([]byte)) error {
	if err := o.normalize(); err != nil {
		return err
	}
	dev := o.CameraDevice
	if dev == "" {
		dev = "/dev/video0"
	}
	if !videoDevice.MatchString(dev) {
		return errors.New("invalid V4L2 camera path")
	}
	if g := loadGST(); g != nil {
		if e := g.probe(ctx, o.Encoder); e != nil {
			for _, caps := range []string{"video/x-raw", "image/jpeg ! jpegdec"} {
				src := "v4l2src device=" + dev + " do-timestamp=true ! " + caps + " ! queue max-size-buffers=2 max-size-time=0 max-size-bytes=0 leaky=downstream ! "
				if err := g.run(ctx, src, o, e.backend, min(20, o.FPS), 3*time.Second, emit); err == nil || ctx.Err() != nil {
					return err
				}
			}
		}
	}
	return encodeV4L2(ctx, dev, o, emit)
}
