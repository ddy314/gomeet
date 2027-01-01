package vcodec

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
)

type Options struct {
	Width, Height, FPS, Bitrate int // output dimensions, frames/s and bits/s
	Camera                      bool
	CameraDevice, Encoder       string
	gpuFilters                  bool // selected by the full pipeline probe
}

// PreferredEncoder reports the process-wide preference for capture paths
// that can bypass FFmpeg. Explicit Options.Encoder values take precedence.
func PreferredEncoder() string {
	name := strings.ToLower(strings.TrimSpace(os.Getenv("GOMEET_VIDEO_ENCODER")))
	if name == "" || !knownEncoder(name) {
		return "auto"
	}
	return name
}

func knownEncoder(name string) bool {
	switch name {
	case "auto", "openh264", "libx264", "h264_nvenc", "h264_qsv", "h264_amf", "h264_vaapi":
		return true
	}
	return false
}

func (o *Options) normalize() error {
	defaults := Options{Width: 1920, Height: 1080, FPS: 60, Bitrate: 8000000}
	if o.Camera {
		defaults = Options{Width: 1280, Height: 720, FPS: 30, Bitrate: 2500000}
	}
	o.Width = cmp.Or(o.Width, defaults.Width)
	o.Height = cmp.Or(o.Height, defaults.Height)
	o.FPS = cmp.Or(o.FPS, defaults.FPS)
	o.Bitrate = cmp.Or(o.Bitrate, defaults.Bitrate)
	if o.Width < 2 || o.Width > maxWidth || o.Width%2 != 0 ||
		o.Height < 2 || o.Height > maxHeight || o.Height%2 != 0 ||
		o.FPS < 1 || o.FPS > 120 || o.Bitrate < 1 || o.Bitrate > 250000000 {
		return errors.New("invalid H.264 output dimensions, frame rate or bit rate")
	}
	if o.Encoder == "" {
		o.Encoder = PreferredEncoder()
	}
	if knownEncoder(o.Encoder) {
		return nil
	}
	return fmt.Errorf("unknown H.264 encoder %q", o.Encoder)
}

// Encode accepts immutable RGBA frames and emits owned Annex B access units.
// Prefer a native device and in-process codec, retaining a CLI fallback.
func Encode(ctx context.Context, o Options, frames <-chan *image.RGBA, emit func([]byte)) error {
	if err := o.normalize(); err != nil {
		return err
	}
	if os.Getenv("GOMEET_MEDIA") != "cli" && o.Camera && frames == nil && o.Encoder == "auto" {
		if err := EncodeNativeCamera(ctx, o, emit); err == nil || ctx.Err() != nil || Path() == "" {
			return err
		}
	}
	if frames != nil && (o.Encoder == "auto" || o.Encoder == "openh264" || o.Encoder == "h264_nvenc" || o.Encoder == "h264_vaapi") {
		if a := nativeMedia(); a != nil {
			if err := a.encodeFrames(ctx, o, frames, emit); err == nil || ctx.Err() != nil || Path() == "" {
				return err
			}
		}
	}
	if o.Encoder == "openh264" {
		o.Encoder = "libx264"
	}
	path := Path()
	if path == "" {
		return errors.New("ffmpeg not found")
	}
	if !o.Camera && frames == nil {
		return errors.New("screen capture needs a frame stream")
	}
	auto := o.Encoder == "" || o.Encoder == "auto"
	o = chooseEncoder(ctx, path, o, o.Camera && frames == nil)
	return encode(ctx, path, o, auto, frames, emit)
}

func encode(ctx context.Context, path string, o Options, auto bool, frames <-chan *image.RGBA, emit func([]byte)) error {
	// Drivers can still reject a live session after a successful probe.
	// Retry with CPU filters before abandoning the selected encoder.
	// VA-API always needs an upload, even after software conversion.
	fallback := func() bool {
		if ctx.Err() != nil {
			return false
		}
		if o.gpuFilters {
			o.gpuFilters = false
			return true
		}
		if !auto || o.Encoder == "libx264" {
			return false
		}
		o.Encoder = "libx264"
		return true
	}
	if frames == nil {
		err := encodeCamera(ctx, path, o, emit)
		for err != nil && fallback() {
			err = encodeCamera(ctx, path, o, emit)
		}
		return err
	}
	first := nextFrame(ctx, frames)
	for first != nil {
		size := first.Rect.Size()
		latest := first

		feed := func(ctx context.Context, w io.Writer) error {
			// Raw video has no in-band dimensions. Drain and reopen at a
			// resize boundary, keeping the first frame of the new size.
			for first != nil && first.Rect.Size() == size {
				latest = first
				if err := writeFrame(w, first); err != nil {
					return err
				}
				first = nextFrame(ctx, frames)
			}
			return nil
		}
		drain := func(r io.Reader) error { return readUnits(r, emit) }
		if err := run(ctx, path, o.rgbaArgs(size), feed, drain); err != nil {
			if !fallback() {
				return err
			}
			if first == nil {
				first = latest
			}
		}
	}
	return ctx.Err()
}

func (o Options) rgbaArgs(size image.Point) []string {
	args := []string{"-loglevel", "error", "-filter_threads", "4", "-probesize", "32", "-analyzeduration", "1",
		"-protocol_whitelist", "pipe", "-f", "rawvideo", "-pix_fmt", "rgba", "-s", fmt.Sprintf("%dx%d", size.X, size.Y),
		"-framerate", strconv.Itoa(o.FPS), "-use_wallclock_as_timestamps", "1", "-i", "pipe:0"}
	return append(append(o.deviceArgs(), args...), o.outputArgs(false)...)
}

func nextFrame(ctx context.Context, frames <-chan *image.RGBA) *image.RGBA {
	for {
		select {
		case <-ctx.Done():
			return nil
		case img, ok := <-frames:
			if !ok {
				return nil
			}
			if img != nil && !img.Rect.Empty() {
				return img
			}
		}
	}
}

func writeFrame(w io.Writer, img *image.RGBA) error {
	row, height := img.Rect.Dx()*4, img.Rect.Dy()
	if row == img.Stride {
		_, err := w.Write(img.Pix[:row*height])
		return err
	}
	for y := 0; y < height; y++ {
		start := y * img.Stride
		if _, err := w.Write(img.Pix[start : start+row]); err != nil {
			return err
		}
	}
	return nil
}

func (o Options) outputArgs(camera bool) []string {
	if o.gpuFilters {
		return o.filteredArgs(o.gpuScale(camera, false))
	}
	format := "yuv420p"
	if o.Encoder != "libx264" {
		format = "nv12"
	}
	// Keep the desktop's actual aspect ratio. Encoding a 16:9 black
	// border here would add a second letterbox on a different display.
	scale := fmt.Sprintf("scale=%d:%d:flags=fast_bilinear:force_original_aspect_ratio=decrease:force_divisible_by=2", o.Width, o.Height)
	if camera {
		scale = o.cameraRate() + scale + fmt.Sprintf(",pad=%d:%d:(ow-iw)/2:(oh-ih)/2", o.Width, o.Height)
	}
	scale += ",setsar=1,format=" + format
	if o.Encoder == "h264_vaapi" {
		scale += ",hwupload"
	}
	return o.filteredArgs(scale)
}

// The fps filter waits for the next camera frame and may repeat stale
// pixels. Forward the first frame of each output time slot immediately.
// Accept untimed inputs and recover if the device resets its clock.
func (o Options) cameraRate() string {
	return fmt.Sprintf("select='isnan(t)+isnan(prev_selected_t)+lt(t,prev_selected_t)+gt(round((t-start_t)*%[1]d),round((prev_selected_t-start_t)*%[1]d))',", o.FPS)
}

func (o Options) filteredArgs(scale string) []string {
	return append([]string{"-map", "0:v:0", "-vf", scale}, o.codecArgs()...)
}

// A full desktop refresh can consume hundreds of milliseconds of uplink.
// A viewer can request an immediate IDR after a lost reference. Keep a
// periodic fallback for older viewers, and avoid all-intra at low FPS.
func (o Options) keyInterval() int {
	if o.Camera {
		return 1
	}
	return 2
}

func (o Options) gop() int {
	return max(6, o.FPS*o.keyInterval())
}

func (o Options) codecArgs() []string {
	args := []string{"-c:v", o.Encoder}
	args = append(args, passThrough()...)
	switch o.Encoder {
	case "libx264":
		args = append(args, "-preset", "ultrafast", "-tune", "zerolatency", "-threads", "4", "-forced-idr", "1", "-x264-params", "aud=1:repeat-headers=1:scenecut=0")
	case "h264_nvenc":
		args = append(args, "-preset", "p3", "-tune", "ull", "-delay", "0", "-zerolatency", "1", "-forced-idr", "1", "-aud", "1")
	case "h264_vaapi":
		args = append(args, "-async_depth", "1", "-aud", "1")
	case "h264_qsv":
		args = append(args, "-preset", "veryfast", "-async_depth", "1", "-look_ahead", "0", "-forced_idr", "1", "-aud", "1")
	case "h264_amf":
		args = append(args, "-usage", "ultralowlatency", "-quality", "speed", "-forced_idr", "1", "-aud", "1")
	}
	// A quiet screen can arrive at a fraction of the nominal frame rate.
	// Use wall-clock PTS in addition to the frame-count GOP limit.
	bitrate := strconv.Itoa(o.Bitrate)
	return append(args, "-bf", "0", "-g", strconv.Itoa(o.gop()), "-force_key_frames", fmt.Sprintf("expr:if(isnan(prev_forced_t),1,gte(t,prev_forced_t+%d))", o.keyInterval()),
		"-b:v", bitrate, "-maxrate", bitrate, "-bufsize", strconv.Itoa(o.Bitrate/2), "-flush_packets", "1", "-f", encoderMux(), "pipe:1")
}

// The first frame and every forced IDR must allow a peer to join midstream.
func independentUnit(unit []byte) bool {
	var types uint32
	for {
		i := bytes.Index(unit, []byte{0, 0, 1})
		if i < 0 || len(unit) < i+4 {
			break
		}
		types |= 1 << (unit[i+3] & 31)
		unit = unit[i+4:]
	}
	const key = 1<<9 | 1<<7 | 1<<8 | 1<<5
	return types&key == key
}

func validProbe(data []byte) bool {
	count := 0
	valid := true
	err := readUnits(bytes.NewReader(data), func(unit []byte) {
		count++
		if count != 2 && !independentUnit(unit) {
			valid = false
		}
	})
	return err == nil && count == 3 && valid
}

func readUnits(r io.Reader, emit func([]byte)) error {
	in := bufio.NewReaderSize(r, 64<<10)
	head, _ := in.Peek(4)
	if string(head) == "RIFF" {
		return readAVI(in, "H264", nil, func(_, _ int, unit []byte) { emit(unit) })
	}
	if string(head) == "--Go" {
		return readMultipart(in, emit)
	}
	// Compatibility path. The encoder inserts AUDs before all slices of
	// each picture. Scan each byte at most once, even for large IDRs.
	s := bufio.NewScanner(in)
	s.Buffer(make([]byte, 64<<10), maxUnit)
	offset := 0
	s.Split(func(data []byte, atEOF bool) (int, []byte, error) {
		for offset+4 <= len(data) {
			i := bytes.Index(data[offset:], []byte{0, 0, 1})
			if i < 0 {
				offset = len(data) - 2
				break
			}
			i += offset
			if i+3 == len(data) {
				offset = i
				break
			}
			offset = i + 4
			if data[i+3]&31 != 9 {
				continue
			}
			if i > 0 && data[i-1] == 0 {
				i--
			}
			if i > 0 {
				offset = 0
				return i, data[:i], nil
			}
		}
		if atEOF && len(data) > 0 {
			return len(data), data, nil
		}
		return 0, nil, nil
	})
	for s.Scan() {
		emit(bytes.Clone(s.Bytes()))
	}
	return s.Err()
}

func encodeCamera(ctx context.Context, path string, o Options, emit func([]byte)) error {
	format, device := "v4l2", o.CameraDevice
	switch runtime.GOOS {
	case "linux":
		if device == "" {
			device = "/dev/video0"
		}
	case "windows":
		format = "dshow"
		if device == "" {
			list, cancel := context.WithTimeout(ctx, 5*time.Second)
			data, _ := command(list, path, "-list_devices", "true", "-f", "dshow", "-i", "dummy").CombinedOutput()
			cancel()
			if err := ctx.Err(); err != nil {
				return err
			}
			device = firstCamera(string(data))
			if device == "" {
				return errors.New("no DirectShow video device found")
			}
		}
		device = "video=" + device
	default:
		return errors.New("camera capture requires Linux or Windows")
	}
	// Prefer MJPEG on V4L2 for USB cameras that only reach HD frame rates
	// in compressed modes. Always leave the driver's native mode as fallback.
	requested := []string{"-video_size", fmt.Sprintf("%dx%d", o.Width, o.Height), "-framerate", strconv.Itoa(o.FPS)}
	modes := [][]string{requested, nil}
	if format == "v4l2" {
		modes = [][]string{append([]string{"-input_format", "mjpeg"}, requested...), requested, nil}
	}
	for i, mode := range modes {
		// A compressed camera can decode directly to the encoder device.
		// Retry the same MJPEG mode with software decode on unsupported
		// profiles (particularly USB cameras producing 4:2:2 JPEG).
		// With DirectShow the explicit mjpeg_cuvid decoder also requests
		// MJPEG capture. The second attempt restores driver negotiation.
		direct := i == 0 && o.gpuFilters && (format == "v4l2" || o.Encoder == "h264_nvenc")
		for {
			args := append(o.deviceArgs(), "-loglevel", "error", "-filter_threads", "4", "-probesize", "32", "-analyzeduration", "1", "-threads", "1", "-f", format)
			args = append(args, mode...)
			var out []string
			if direct {
				args = append(args, o.mjpegArgs()...)
				out = o.filteredArgs(o.gpuScale(true, true))
			} else {
				out = o.outputArgs(true)
			}
			args = append(args, "-i", device)
			sent := false
			err := run(ctx, path, append(args, out...), nil, func(r io.Reader) error {
				return readUnits(r, func(data []byte) { sent = true; emit(data) })
			})
			if mode == nil || sent || err == nil || ctx.Err() != nil {
				return err
			}
			if !direct {
				break
			}
			direct = false
		}
	}
	return nil
}

func firstCamera(output string) string {
	legacyVideoList := false
	for line := range strings.SplitSeq(output, "\n") {
		// Older DirectShow listings group devices under separate headings.
		if strings.Contains(line, "DirectShow video devices") {
			legacyVideoList = true
			continue
		}
		if strings.Contains(line, "DirectShow audio devices") {
			legacyVideoList = false
			continue
		}
		prefix, quoted, ok := strings.Cut(line, "\"")
		if !ok {
			continue
		}
		name, suffix, ok := strings.Cut(quoted, "\"")
		if ok && !strings.Contains(prefix, "Alternative name") && (legacyVideoList || strings.TrimSpace(suffix) == "(video)") {
			return name
		}
	}
	return ""
}

// GStreamer multipartmux emits the AU length before each buffer. Read
// exactly that many bytes without waiting for the next MIME boundary.
func readMultipart(in *bufio.Reader, emit func([]byte)) error {
	for {
		if _, err := in.Peek(1); err == io.EOF {
			return nil
		} else if err != nil {
			return err
		}
		var n int
		if _, err := fmt.Fscanf(in, "--GoMeet\r\nContent-Type: video/x-h264\r\nContent-Length: %d\r\n\r\n", &n); err != nil {
			return fmt.Errorf("invalid video part: %w", err)
		}
		if n < 1 || n > maxUnit {
			return errors.New("invalid H.264 part size")
		}
		data := make([]byte, n)
		if _, err := io.ReadFull(in, data); err != nil {
			return err
		}
		var tail [2]byte
		if _, err := io.ReadFull(in, tail[:]); err != nil || string(tail[:]) != "\r\n" {
			return errors.New("invalid video part ending")
		}
		emit(data)
	}
}
