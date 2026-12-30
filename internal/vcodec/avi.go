package vcodec

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

// Use length-delimited H.264 packets on the local pipe, so even a
// one-frame desktop update can be delivered before the next capture.
// Minimal FFmpeg builds without AVI still work with Annex B and AUDs.
var encoderMux = sync.OnceValue(func() string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	list, err := command(ctx, Path(), "-muxers").Output()
	if err == nil && bytes.Contains(list, []byte(" avi ")) {
		return "avi"
	}
	return "h264"
})

// Only accept the single video stream written to a non-seekable pipe
// by FFmpeg. Bound the header, geometry and payload independently.
func readAVI(r io.Reader, format string, free chan []byte, emit func(int, int, []byte)) error {
	in := bufio.NewReaderSize(r, 64<<10)
	var h [12]byte
	if _, err := io.ReadFull(in, h[:]); err != nil {
		return err
	}
	if string(h[:4]) != "RIFF" || string(h[8:]) != "AVI " {
		return errors.New("invalid video container")
	}
	var width, height int
	for remaining := 1 << 20; ; {
		if _, err := io.ReadFull(in, h[:8]); err != nil {
			return err
		}
		n := binary.LittleEndian.Uint32(h[4:])
		remaining -= 8
		if string(h[:4]) == "LIST" {
			if _, err := io.ReadFull(in, h[8:]); err != nil {
				return err
			}
			if string(h[8:]) == "movi" {
				break
			}
			remaining -= 4
			if n < 4 {
				return errors.New("invalid AVI list")
			}
			if string(h[8:]) == "hdrl" || string(h[8:]) == "strl" {
				n = 0
			} else {
				n -= 4
			}
		}
		if n > 1<<20 || int(n) > remaining {
			return errors.New("oversized video header")
		}
		if string(h[:4]) == "strf" {
			if n < 40 {
				return errors.New("short video format")
			}
			b, err := in.Peek(40)
			if err != nil {
				return err
			}
			width, height = int(binary.LittleEndian.Uint32(b[4:])), int(binary.LittleEndian.Uint32(b[8:]))
			if string(b[16:20]) != format {
				return fmt.Errorf("expected %s video", format)
			}
		}
		size := int(n + n%2)
		remaining -= size
		if _, err := in.Discard(size); err != nil {
			return err
		}
	}
	if width < 2 || width > maxWidth || width%2 != 0 || height < 2 || height > maxHeight || height%2 != 0 {
		return fmt.Errorf("invalid AVI dimensions %d x %d", width, height)
	}
	end := width * height
	for {
		if _, err := io.ReadFull(in, h[:8]); err == io.EOF {
			return nil
		} else if err != nil {
			return err
		}
		if string(h[:4]) != "00dc" && string(h[:4]) != "00db" {
			return errors.New("unexpected video chunk")
		}
		n := binary.LittleEndian.Uint32(h[4:])
		if n == 0 {
			continue
		} // AVI timestamp padding
		if n > maxUnit || (format == "NV12" && n != uint32(end+end/2)) {
			return errors.New("invalid AVI frame size")
		}
		var pix []byte
		select {
		case pix = <-free:
		default:
		}
		if len(pix) != int(n) {
			pix = make([]byte, int(n))
		}
		if _, err := io.ReadFull(in, pix); err != nil {
			return err
		}
		if n%2 != 0 {
			if _, err := in.ReadByte(); err != nil {
				return io.ErrUnexpectedEOF
			}
		}
		emit(width, height, pix)
	}
}
