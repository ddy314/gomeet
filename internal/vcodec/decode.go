package vcodec

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"sync/atomic"
	"time"
)

const (
	maxWidth  = 2560
	maxHeight = 1440
	maxUnit   = 16 << 20
)

// Decode accepts complete Annex B access units. Each callback owns its pixels.
// Closing input drains the decoder. Context cancellation aborts it instead.
func Decode(ctx context.Context, input <-chan []byte, emit func(*image.RGBA)) error {
	return decodeStream(ctx, input, []string{"pam"}, func(_ string, r io.Reader, _ func()) error { return readFrames(r, emit) })
}

// DecodeYUV keeps 4:2:0 samples in their native video format across the
// pipe. PGMYUV carries a size on each frame, including after a resize.
func DecodeYUV(ctx context.Context, input <-chan []byte, emit func(*image.YCbCr)) error {
	return decodeStream(ctx, input, []string{"pgmyuv"}, func(_ string, r io.Reader, _ func()) error { return readYUV(r, emit) })
}

func decoderArgs(mode string) []string {
	// Restrict the demuxer and protocols before reading untrusted input.
	args := []string{"-loglevel", "error", "-filter_threads", "4", "-probesize", "32", "-analyzeduration", "1",
		"-protocol_whitelist", "pipe", "-f", "h264", "-c:v", "h264", "-max_pixels", "9437184",
		"-threads", "4", "-thread_type", "slice", "-flags", "+low_delay"}
	size := fmt.Sprintf("w='min(%d,iw)':h='min(%d,ih)':force_original_aspect_ratio=decrease:force_divisible_by=2", maxWidth, maxHeight)
	scale := "scale=" + size + ":flags=fast_bilinear"
	codec, pixels, container := "rawvideo", "nv12", "avi"
	switch mode {
	case "pam":
		codec, pixels, container = "pam", "rgba", "image2pipe"
	case "pgmyuv":
		codec, pixels, container = "pgmyuv", "yuv420p", "image2pipe"
	case "cuda", "vaapi", "d3d11va":
		// An explicit hardware output format and hwdownload prevent a
		// silent software decode from being reported as hardware.
		format := mode
		if mode == "d3d11va" {
			format = "d3d11"
			scale = "hwdownload,format=nv12," + scale
		} else {
			scale = "scale_" + mode + "=" + size + ":format=nv12,hwdownload,format=nv12"
		}
		args = append(args, "-hwaccel", mode, "-hwaccel_output_format", format)
	}
	args = append(args, "-i", "pipe:0", "-map", "0:v:0", "-vf", scale+",setsar=1", "-noautoscale")
	args = append(args, passThrough()...)
	return append(args, "-c:v", codec, "-pix_fmt", pixels, "-threads", "1", "-f", container, "-flush_packets", "1", "pipe:1")
}

func decodeStream(ctx context.Context, input <-chan []byte, modes []string, read func(string, io.Reader, func()) error) error {
	path := Path()
	if path == "" {
		return errors.New("ffmpeg not found")
	}
	// Reopen on SPS changes. Keep a bounded prefix of compressed units
	// until the first frame, so a rejected device cannot consume the IDR.
	var pending [][]byte
	waitKey := false
	for {
		mode := modes[0]
		attempt, cancel := context.WithCancel(ctx)
		var startup *time.Timer
		var ready atomic.Bool
		var replay [][]byte
		total := 0
		replayLost := false
		feed := func(ctx context.Context, w io.Writer) error {
			var previous []byte
			aud := []byte{0, 0, 0, 1, 9, 0xf0}
			for {
				var unit []byte
				if len(pending) > 0 {
					unit = pending[0]
					pending = pending[1:]
				} else {
					select {
					case <-ctx.Done():
						return ctx.Err()
					case b, ok := <-input:
						if !ok {
							return nil
						}
						unit = b
					}
				}
				if len(unit) == 0 {
					continue
				}
				if len(unit) > maxUnit {
					return errors.New("H.264 access unit too large")
				}
				if sps := sequenceParams(unit); len(sps) != 0 {
					if previous != nil && !bytes.Equal(previous, sps) {
						pending = append([][]byte{unit}, pending...)
						return nil
					}
					waitKey = false
					if previous == nil {
						previous = bytes.Clone(sps)
					}
				}
				if waitKey {
					continue
				}
				// Drivers can hang or consume packets without returning a
				// surface. Start the deadline only after receiving video.
				if startup == nil && len(modes) > 1 {
					startup = time.AfterFunc(4*time.Second, func() {
						if !ready.Load() {
							cancel()
						}
					})
				}
				if len(modes) > 1 && !ready.Load() && !replayLost {
					total += len(unit)
					if total > 8<<20 || len(replay) >= 32 {
						replayLost = true
						replay = nil
					} else {
						replay = append(replay, unit)
					}
				} else {
					replay = nil
				}
				if _, err := w.Write(unit); err != nil {
					return err
				}
				// End the current frame even if the shared desktop goes idle.
				if _, err := w.Write(aud); err != nil {
					return err
				}
			}
		}
		err := runVideo(attempt, path, decoderArgs(mode), feed, func(r io.Reader) error { return read(mode, r, func() { ready.Store(true) }) }, true)
		cancel()
		if startup != nil {
			startup.Stop()
		}
		if err != nil {
			if ctx.Err() != nil || len(modes) == 1 {
				return err
			}
			if ready.Load() || replayLost {
				waitKey = true
			} else {
				pending = append(replay, pending...)
			}
			modes = modes[1:]
			continue
		}
		if len(pending) == 0 {
			return nil
		}
	}
}

func sequenceParams(unit []byte) []byte {
	prefix := []byte{0, 0, 1}
	for {
		i := bytes.Index(unit, prefix)
		if i < 0 || i+3 >= len(unit) {
			return nil
		}
		unit = unit[i+3:]
		switch unit[0] & 31 {
		case 1, 5:
			return nil
		case 7:
			if end := bytes.Index(unit, prefix); end >= 0 {
				unit = unit[:end]
			}
			return bytes.TrimRight(unit, "\x00")
		}
	}
}

// PAM preserves frame dimensions when the sender changes stream resolution.
// Only accept FFmpeg's RGBA layout and bound allocations independently of it.
func readFrames(r io.Reader, emit func(*image.RGBA)) error {
	in := bufio.NewReaderSize(r, 64<<10)
	for {
		if _, err := in.Peek(1); err == io.EOF {
			return nil
		} else if err != nil {
			return err
		}
		var width, height int
		_, err := fmt.Fscanf(in, "P7\nWIDTH %d\nHEIGHT %d\nDEPTH 4\nMAXVAL 255\nTUPLTYPE RGB_ALPHA\nENDHDR\n", &width, &height)
		if err != nil {
			return fmt.Errorf("ffmpeg PAM header: %w", err)
		}
		if width < 1 || width > maxWidth || height < 1 || height > maxHeight {
			return fmt.Errorf("unexpected decoded size %dx%d", width, height)
		}
		img := image.NewRGBA(image.Rect(0, 0, width, height))
		if _, err := io.ReadFull(in, img.Pix); err != nil {
			return err
		}
		emit(img)
	}
}

// PGMYUV stores Cb and Cr side by side on each row following the Y plane.
// Use a full-width chroma stride, avoiding a second frame-sized copy.
func readYUV(r io.Reader, emit func(*image.YCbCr)) error {
	in := bufio.NewReaderSize(r, 64<<10)
	for {
		if _, err := in.Peek(1); err == io.EOF {
			return nil
		} else if err != nil {
			return err
		}
		var width, rows int
		if _, err := fmt.Fscanf(in, "P5\n%d %d\n255\n", &width, &rows); err != nil {
			return fmt.Errorf("invalid video header: %w", err)
		}
		if width < 2 || width > maxWidth || width%2 != 0 || rows < 3 || rows > 3*maxHeight/2 || rows%3 != 0 {
			return fmt.Errorf("invalid video dimensions %d x %d", width, rows)
		}
		height := rows / 3 * 2
		pix := make([]byte, width*rows)
		if _, err := io.ReadFull(in, pix); err != nil {
			return err
		}
		end := width * height
		emit(&image.YCbCr{Y: pix[:end:end], Cb: pix[end:], Cr: pix[end+width/2:], YStride: width, CStride: width,
			SubsampleRatio: image.YCbCrSubsampleRatio420, Rect: image.Rect(0, 0, width, height)})
	}
}
