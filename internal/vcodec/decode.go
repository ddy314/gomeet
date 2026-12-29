package vcodec

import (
	"bufio"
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
	args = append(args, "-c:v", "pam", "-pix_fmt", "rgba", "-f", "image2pipe", "-flush_packets", "1", "pipe:1")
	feed := func(ctx context.Context, w io.Writer) error {
		// The H.264 parser otherwise waits for the next frame to delimit
		// this one, a noticeable delay during a static screen share.
		aud := []byte{0, 0, 0, 1, 9, 0xf0}
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case unit, ok := <-input:
				if !ok {
					return nil
				}
				if len(unit) == 0 {
					continue
				}
				if len(unit) > maxUnit {
					return errors.New("H.264 access unit too large")
				}
				if _, err := w.Write(unit); err != nil {
					return err
				}
				if _, err := w.Write(aud); err != nil {
					return err
				}
			}
		}
	}
	return run(ctx, path, args, feed, func(r io.Reader) error { return readFrames(r, emit) })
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
