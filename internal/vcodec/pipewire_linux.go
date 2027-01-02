package vcodec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"time"
)

// PipeWireEncoder passes the portal's scoped socket, never the user's
// default PipeWire connection, to GStreamer.
type PipeWireEncoder struct {
	native    *nativeGST
	path      string
	backend   string
	multipart bool
}

func ProbePipeWire(ctx context.Context) *PipeWireEncoder {
	pref := PreferredEncoder()
	if pref != "auto" && pref != "h264_nvenc" && pref != "h264_vaapi" {
		return nil
	}
	if e := probeNativeGST(ctx, pref); e != nil {
		return e
	}
	path, err := exec.LookPath("gst-launch-1.0")
	if err != nil {
		return nil
	}
	probe, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	// Older versions lack the keepalive property used for static desktops.
	// Choose compatibility capture before asking the user for a screen.
	info, err := exec.CommandContext(probe, "gst-inspect-1.0", "pipewiresrc").Output()
	if err != nil || !bytes.Contains(info, []byte("keepalive-time")) {
		return nil
	}
	multipart := exec.CommandContext(probe, "gst-inspect-1.0", "multipartmux").Run() == nil
	for _, backend := range []string{"va", "cuda"} {
		if (backend == "va" && pref == "h264_nvenc") || (backend == "cuda" && pref == "h264_vaapi") {
			continue
		}
		// An advertised plugin may have no usable device. Exercise conversion,
		// encoding and repeated headers before asking for a portal grant.
		o := Options{Width: 640, Height: 360, FPS: 30, Bitrate: 1200000}
		args := []string{"-q", "videotestsrc", "num-buffers=3", "pattern=black", "!", "video/x-raw,format=BGRx,width=800,height=450,framerate=30/1", "!"}
		args = append(args, gstEncoder(o, backend, 2, multipart)...)
		data, err := exec.CommandContext(probe, path, args...).Output()
		if err == nil && validProbe(data) {
			return &PipeWireEncoder{path: path, backend: backend, multipart: multipart}
		}
	}
	return nil
}

// Use fixed output caps with aspect-preserving padding. A window resize
// stays within one H.264 stream. Drop old frames before scaling, never
// between the H.264 encoder and parser.
func gstEncoderChain(o Options, backend string, gop int) []string {
	dim := fmt.Sprintf(",width=%d,height=%d,pixel-aspect-ratio=1/1,colorimetry=bt601", o.Width, o.Height)
	rate := fmt.Sprintf("bitrate=%d", o.Bitrate/1000)
	key := "gop-size=" + strconv.Itoa(gop)
	args := []string{"videorate", "name=limiter", "drop-only=true", "max-rate=" + strconv.Itoa(o.FPS), "!"}
	if !o.Camera {
		// For 0/1 (variable) portal streams max-rate alone negotiates
		// 0/1 all the way to NVENC and passes every buffer. Prefer the
		// requested rate, but allow fixed-rate sources slower than it.
		// drop-only never invents duplicate desktop frames.
		// Put both constraints in a single filter. gst_parse_launch
		// cannot parse two adjacent caps expressions.
		raw := "video/x-raw(ANY)"
		if backend == "gl" {
			raw = "video/x-raw(memory:DMABuf)"
		}
		fps := strconv.Itoa(o.FPS) + "/1"
		caps := raw + ",framerate=" + fps
		if o.FPS > 1 {
			caps += ";" + raw + ",framerate=(fraction)[1/1," + fps + "]"
		}
		args = append(args, caps, "!")
	} else if backend == "gl" {
		args = append(args, "video/x-raw(memory:DMABuf)", "!")
	}
	switch backend {
	case "va":
		// vapostproc negotiates DMA-BUF where available, and can also
		// import a shared-memory stream into VA surfaces.
		args = append(args, "vapostproc", "add-borders=true", "!", "video/x-raw(memory:VAMemory),format=NV12"+dim, "!",
			"vah264enc", "name=encoder", "b-frames=0", "key-int-max="+strconv.Itoa(gop), "rate-control=cbr", rate, "aud=true")
	case "gl", "cuda":
		if backend == "gl" {
			// Require an actual DMA-BUF here. Falling back to shared memory
			// should skip GL and use the simpler CUDA upload below.
			args = append(args, "glupload", "!", "glcolorconvert", "!", "video/x-raw(memory:GLMemory),format=RGBA", "!")
		}
		args = append(args, "cudaupload", "!", "cudaconvertscale", "add-borders=true", "!",
			"video/x-raw(memory:CUDAMemory),format=NV12"+dim, "!",
			"nvh264enc", "name=encoder", "aud=true", "bframes=0", "preset=p3", "tune=ultra-low-latency", "zerolatency=true",
			key, "rc-mode=vbr", "max-bitrate="+strconv.Itoa(o.Bitrate/1000), rate, "vbv-buffer-size="+strconv.Itoa(o.Bitrate/2000), "repeat-sequence-header=true")
	default:
		args = append(args, "videoconvertscale", "add-borders=true", "!", "video/x-raw,format=I420"+dim, "!",
			"openh264enc", "name=encoder", "complexity=low", "rate-control=bitrate", "multi-thread=4", key, fmt.Sprintf("bitrate=%d", o.Bitrate))
	}
	args = append(args, "!", "h264parse", "config-interval=-1", "!", "video/x-h264,stream-format=byte-stream,alignment=au", "!")
	return args
}

func gstEncoder(o Options, backend string, gop int, multipart bool) []string {
	args := gstEncoderChain(o, backend, gop)
	if multipart {
		args = append(args, "multipartmux", "boundary=GoMeet", "!")
	}
	return append(args, "fdsink", "fd=1", "sync=false")
}

func (e *PipeWireEncoder) Encode(ctx context.Context, o Options, node uint32, remote func(context.Context) (*os.File, error), emit func([]byte)) error {
	if err := o.normalize(); err != nil {
		return err
	}
	if node == 0 || o.Camera {
		return errors.New("invalid desktop stream")
	}
	modes := []string{e.backend, "software"}
	if e.backend == "software" {
		modes = modes[:1]
	}
	if e.backend == "cuda" {
		modes = []string{"gl", "cuda", "software"}
	}
	for _, mode := range modes {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		fd, err := remote(ctx)
		if err != nil {
			return err
		}
		err = e.pipe(ctx, o, node, mode, fd, emit)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil {
			return nil
		}
	}
	return errors.New("failed to encode portal stream")
}

func (e *PipeWireEncoder) pipe(ctx context.Context, o Options, node uint32, mode string, fd *os.File, emit func([]byte)) error {
	defer fd.Close()
	if e.native != nil {
		src := fmt.Sprintf("pipewiresrc fd=%d path=%d do-timestamp=true keepalive-time=100 ! queue name=screenqueue max-size-buffers=1 max-size-time=0 max-size-bytes=0 leaky=downstream ! ", fd.Fd(), node)
		timeout := 3 * time.Second
		if mode == "gl" {
			timeout = 1100 * time.Millisecond
		}
		return e.native.run(ctx, src, o, mode, o.gop(), timeout, emit)
	}
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	args := []string{"-q", "pipewiresrc", "fd=3", fmt.Sprintf("path=%d", node), "do-timestamp=true", "keepalive-time=100",
		"!", "queue", "max-size-buffers=1", "max-size-time=0", "max-size-bytes=0", "leaky=downstream", "!"}
	args = append(args, gstEncoder(o, mode, o.gop(), e.multipart)...)
	cmd := exec.CommandContext(child, e.path, args...)
	cmd.ExtraFiles = []*os.File{fd}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		return err
	}
	// The display may be driven by a different GPU. Bound the first
	// DMA-BUF negotiation before trying PipeWire's shared-memory buffers.
	timeout := 3 * time.Second
	if mode == "gl" {
		timeout = 1100 * time.Millisecond
	}
	timer := time.AfterFunc(timeout, cancel)
	defer timer.Stop()
	live := false
	err = readUnits(out, func(unit []byte) {
		if child.Err() != nil {
			return
		}
		if !live {
			if !independentUnit(unit) {
				cancel()
				return
			}
			timer.Stop()
			live = true
		}
		emit(unit)
	})
	if err != nil {
		cancel()
	}
	waitErr := cmd.Wait()
	if err != nil {
		return err
	}
	if waitErr != nil {
		return waitErr
	}
	if !live {
		return io.ErrUnexpectedEOF
	}
	return nil
}
