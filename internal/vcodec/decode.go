package vcodec

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"io"
)

const (
	maxWidth  = 2560
	maxHeight = 1440
	maxUnit   = 16 << 20
)

// Decode accepts complete Annex B access units. Each callback owns its pixels.
// Closing input drains the decoder. Context cancellation aborts it instead.
func Decode(ctx context.Context, input <-chan []byte, emit func(*image.RGBA)) error {
	return decodeFrames(ctx, input, []string{"-c:v", "pam", "-pix_fmt", "rgba"}, func(r io.Reader) error { return readFrames(r, emit) })
}

// DecodeYUV keeps 4:2:0 samples in their native video format across the
// pipe. PGMYUV carries a size on each frame, including after a resize.
func DecodeYUV(ctx context.Context, input <-chan []byte, emit func(*image.YCbCr)) error {
	return decodeFrames(ctx, input, []string{"-c:v", "pgmyuv", "-pix_fmt", "yuv420p", "-threads", "1"}, func(r io.Reader) error { return readYUV(r, emit) })
}

func decodeFrames(ctx context.Context, input <-chan []byte, output []string, read func(io.Reader) error) error {
	path := Path()
	if path == "" {
		return errors.New("ffmpeg not found")
	}
	// Restrict the demuxer and protocols before reading untrusted input. Allow
	// 4K sources but scale before any decoded pixels cross the pipe.
	scale := fmt.Sprintf("scale=w='min(%d,iw)':h='min(%d,ih)':force_original_aspect_ratio=decrease:force_divisible_by=2:flags=fast_bilinear,setsar=1", maxWidth, maxHeight)
	args := []string{"-loglevel", "error", "-filter_threads", "4", "-probesize", "32", "-analyzeduration", "1",
		"-protocol_whitelist", "pipe", "-f", "h264", "-c:v", "h264", "-max_pixels", "9437184",
		"-threads", "4", "-thread_type", "slice", "-flags", "+low_delay", "-i", "pipe:0",
		"-map", "0:v:0", "-vf", scale, "-noautoscale"}
	args = append(args, passThrough()...)
	args = append(args, output...)
	args = append(args, "-f", "image2pipe", "-flush_packets", "1", "pipe:1")
	// FFmpeg's output encoder cannot change geometry after its first
	// frame. Drain it when the sender changes its sequence parameters,
	// preserving the keyframe that introduces the new dimensions.
	var pending []byte
	feed := func(ctx context.Context, w io.Writer) error {
		var previous []byte
		aud := []byte{0, 0, 0, 1, 9, 0xf0}
		for {
			unit := pending
			pending = nil
			if len(unit) == 0 {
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
					pending = unit
					return nil
				}
				if previous == nil {
					previous = bytes.Clone(sps)
				}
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
	for {
		if err := run(ctx, path, args, feed, read); err != nil {
			return err
		}
		if pending == nil {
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
