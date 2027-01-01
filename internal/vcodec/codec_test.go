package vcodec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"io"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func TestAnnexB(t *testing.T) {
	// Four and three-byte start codes, multiple slices and byte-wise reads.
	first := []byte{0, 0, 0, 1, 9, 0xf0, 0, 0, 1, 0x67, 8, 0, 0, 1, 0x68, 1, 0, 0, 1, 0x65, 4, 0, 0, 1, 0x65, 5}
	second := []byte{0, 0, 1, 9, 0xf0, 0, 0, 0, 1, 0x41, 4}
	data := bytes.Join([][]byte{first, second, first}, nil)
	if !validProbe(data) || validProbe(bytes.Join([][]byte{first, second, second}, nil)) {
		t.Fatal("bad hardware probe validation")
	}
	var got [][]byte
	if err := readUnits(iotest.OneByteReader(bytes.NewReader(data)), func(b []byte) { got = append(got, b) }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || !bytes.Equal(got[0], first) || !bytes.Equal(got[1], second) || !bytes.Equal(got[2], first) {
		t.Fatalf("bad access units: %x", got)
	}
}

func TestPAMBounds(t *testing.T) {
	header := "P7\nWIDTH %d\nHEIGHT %d\nDEPTH 4\nMAXVAL 255\nTUPLTYPE RGB_ALPHA\nENDHDR\n"
	for _, size := range []image.Point{{0, 0}, {maxWidth + 1, 1}, {1, maxHeight + 1}} {
		err := readFrames(strings.NewReader(fmt.Sprintf(header, size.X, size.Y)), func(*image.RGBA) { t.Fatal("unbounded allocation") })
		if err == nil || err == io.EOF || err == io.ErrUnexpectedEOF {
			t.Fatalf("size %v was not rejected", size)
		}
	}
	pixels := []byte{'\n', 9, 32, 255}
	frame := append([]byte(fmt.Sprintf(header, 1, 1)), pixels...)
	count := 0
	err := readFrames(bytes.NewReader(bytes.Repeat(frame, 2)), func(img *image.RGBA) {
		if !bytes.Equal(img.Pix, pixels) {
			t.Fatalf("wrong pixels %x", img.Pix)
		}
		count++
	})
	if err != nil || count != 2 {
		t.Fatalf("PAM parsing: count=%d err=%v", count, err)
	}
}

func TestDirectShowDevice(t *testing.T) {
	devices := "[dshow @ ...] \"Audio\" (audio)\r\n[dshow @ ...] Alternative name \"@device_pnp_x\"\r\n[dshow @ ...] \"集成 Camera 1\" (video)\r\n[dshow @ ...] \"other\" (video)\r\n"
	if got := firstCamera(devices); got != "集成 Camera 1" {
		t.Fatalf("selected %q", got)
	}
	if got := firstCamera("DirectShow video devices\n[dshow @ ...]  \"USB Cam\"\nDirectShow audio devices\n"); got != "USB Cam" {
		t.Fatalf("legacy list: %q", got)
	}
	if firstCamera("\"mic\" (audio)") != "" {
		t.Fatal("selected audio device")
	}
}

func software(t *testing.T) context.Context {
	t.Helper()
	if Path() == "" {
		t.Skip("no ffmpeg")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	data, err := command(ctx, Path(), "-encoders").Output()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte(" libx264 ")) {
		t.Skip("no libx264")
	}
	return ctx
}

func redImage(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Rect, image.NewUniform(color.RGBA{255, 0, 0, 255}), image.Point{}, draw.Src)
	return img
}

func TestRoundTripResize(t *testing.T) {
	ctx := software(t)
	o := Options{Width: 320, Height: 180, FPS: 2, Bitrate: 1000000, Encoder: "libx264"}
	// Test a non-contiguous subimage followed by an ultrawide input.
	frame := redImage(200, 160).SubImage(image.Rect(4, 6, 132, 134)).(*image.RGBA)
	const gop = 6 // minimum screen GOP at 2 fps
	input := make(chan *image.RGBA, gop+2)
	for range gop + 1 {
		input <- frame
	}
	input <- redImage(5120, 1440)
	close(input)
	var units [][]byte
	err := Encode(ctx, o, input, func(b []byte) { units = append(units, b) })
	if err != nil {
		t.Fatal(err)
	}
	if len(units) != gop+2 || !independentUnit(units[0]) || !independentUnit(units[gop]) {
		t.Fatalf("expected eight frames and repeated headers, got %d", len(units))
	}
	for _, start := range []int{0, gop} {
		for _, yuv := range []bool{false, true} {
			in := make(chan []byte, len(units))
			for _, unit := range units[start:] {
				in <- unit
			}
			close(in)
			count := start
			check := func(img image.Image) {
				size := image.Pt(180, 180)
				if count == gop+1 {
					size = image.Pt(320, 90)
				}
				red, _, _, _ := img.At(5, 5).RGBA()
				if img.Bounds().Size() != size || red < 220*257 {
					t.Errorf("wrong aspect or baked-in bars on frame %d, got %v", count, img.Bounds())
				}
				count++
			}
			if yuv {
				err = DecodeYUV(ctx, in, func(img *image.YCbCr) { check(img) })
			} else {
				err = Decode(ctx, in, func(img *image.RGBA) { check(img) })
			}
			if err != nil || count != len(units) {
				t.Fatalf("decoding from %d, YUV %v, got %d frames: %v", start, yuv, count-start, err)
			}
		}
	}
}

func TestLiveFrameAndCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(software(t))
	defer cancel()
	input := make(chan *image.RGBA, 2)
	frame := redImage(320, 180)
	input <- frame
	input <- frame
	units := make(chan []byte, 2)
	pixels := make(chan *image.RGBA, 2)
	done := make(chan error, 2)
	go func() { done <- Encode(ctx, Options{Width: 320, Height: 180}, input, func(b []byte) { units <- b }) }()
	go func() { done <- Decode(ctx, units, func(img *image.RGBA) { pixels <- img }) }()
	select {
	case <-ctx.Done():
		t.Fatal("pipeline stalled without EOF")
	case err := <-done:
		t.Fatalf("premature exit: %v", err)
	case img := <-pixels:
		if img.RGBAAt(50, 50).R < 220 {
			t.Fatal("incorrect live image")
		}
	}
	cancel()
	for range 2 {
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("FFmpeg didn't stop")
		}
	}
}

func TestDecode4K(t *testing.T) {
	ctx := software(t)
	data, err := command(ctx, Path(), "-loglevel", "error", "-f", "lavfi", "-i", "color=blue:size=3840x2160", "-frames:v", "1", "-c:v", "libx264", "-preset", "ultrafast", "-threads", "4", "-f", "h264", "pipe:1").Output()
	if err != nil {
		t.Fatal(err)
	}
	in := make(chan []byte, 1)
	in <- data
	close(in)
	var size image.Point
	if err := Decode(ctx, in, func(img *image.RGBA) { size = img.Rect.Size() }); err != nil {
		t.Fatal(err)
	}
	if size != image.Pt(maxWidth, maxHeight) {
		t.Fatalf("4K output %v", size)
	}
}

func TestStaticRefresh(t *testing.T) {
	ctx, cancel := context.WithCancel(software(t))
	defer cancel()
	input := make(chan *image.RGBA, 2)
	frame := redImage(320, 180)
	input <- frame
	input <- frame
	out := make(chan []byte, 128)
	done := make(chan error, 1)
	go func() {
		done <- Encode(ctx, Options{Width: 320, Height: 180, FPS: 60, Encoder: "libx264"}, input, func(b []byte) {
			select {
			case out <- b:
			case <-ctx.Done():
			}
		})
	}()
	var data []byte
	select {
	case <-ctx.Done():
		t.Fatal("missing first access unit")
	case err := <-done:
		t.Fatalf("premature exit: %v", err)
	case data = <-out:
	}
	// A static desktop arriving well below the negotiated frame rate
	// must produce a fresh IDR for a participant joining after two seconds.
	time.Sleep(2100 * time.Millisecond)
	input <- frame
	close(input)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	close(out)
	for b := range out {
		data = append(data, b...)
	}
	if !validProbe(data) {
		t.Fatal("no independently decodable frame after idle interval")
	}
}

func BenchmarkRoundTrip(b *testing.B) {
	if Path() == "" {
		b.Skip("no ffmpeg")
	}
	for _, size := range []image.Point{{1920, 1080}, {2560, 1440}} {
		b.Run(fmt.Sprintf("%dx%d", size.X, size.Y), func(b *testing.B) {
			ctx, cancel := context.WithCancel(b.Context())
			defer cancel()
			src := make(chan *image.RGBA, 2)
			stream := make(chan []byte, 4)
			done := make(chan error, 1)
			frames := [2]*image.RGBA{redImage(size.X, size.Y), redImage(size.X, size.Y)}
			draw.Draw(frames[1], image.Rect(size.X/2, 0, size.X, size.Y/2), image.Black, image.Point{}, draw.Src)
			opts := Options{Width: size.X, Height: size.Y, FPS: 60, Bitrate: 12000000, Encoder: "libx264"}
			b.ResetTimer()
			go func() {
				defer close(src)
				for i := range b.N {
					select {
					case <-ctx.Done():
						return
					case src <- frames[i%2]:
					}
				}
			}()
			go func() {
				defer close(stream)
				done <- Encode(ctx, opts, src, func(data []byte) {
					select {
					case <-ctx.Done():
					case stream <- data:
					}
				})
			}()
			count := 0
			if err := Decode(ctx, stream, func(*image.RGBA) { count++ }); err != nil {
				b.Fatal(err)
			}
			if err := <-done; err != nil {
				b.Fatal(err)
			}
			if count != b.N {
				b.Fatalf("got %d of %d frames", count, b.N)
			}
			b.ReportMetric(float64(count)/b.Elapsed().Seconds(), "frames/s")
		})
	}
}

func TestFailedLiveEncoder(t *testing.T) {
	ctx := software(t)
	// Simulate hardware disappearing between probe and the first live frame.
	o := Options{Width: 320, Height: 180, FPS: 30, Bitrate: 1000000, Encoder: "missing-hardware-codec"}
	frames := make(chan *image.RGBA, 1)
	frames <- redImage(320, 180)
	close(frames)
	count := 0
	err := encode(ctx, Path(), o, true, frames, func(data []byte) { count++ })
	if err != nil || count != 1 {
		t.Fatalf("fallback: %d frames, %v", count, err)
	}
	// A failed child must also wake a producer blocked on its input channel.
	blocked := make(chan *image.RGBA, 1)
	blocked <- redImage(2, 2)
	err = encode(ctx, Path(), o, false, blocked, func([]byte) { t.Error("explicit selection fell back") })
	if err == nil || ctx.Err() != nil {
		t.Fatalf("expected prompt process failure, got %v", err)
	}
}

func TestCameraFilter(t *testing.T) {
	ctx := software(t)
	o := Options{Camera: true, Encoder: "libx264"}
	if err := o.normalize(); err != nil {
		t.Fatal(err)
	}
	args := []string{"-loglevel", "error", "-f", "lavfi", "-i", "color=red:size=640x480:rate=15", "-frames:v", "3"}
	count := 0
	err := run(ctx, Path(), append(args, o.outputArgs(true)...), nil, func(r io.Reader) error {
		return readUnits(r, func([]byte) { count++ })
	})
	if err != nil || count != 3 {
		t.Fatalf("camera filter: %d units, %v", count, err)
	}
}

func TestYUVInput(t *testing.T) {
	for _, header := range []string{"P5\n2562 3\n255\n", "P5\n2 2163\n255\n", "P5\n3 3\n255\n", "P5\n2 4\n255\n", "P5\n2 3\n255\n"} {
		if readYUV(bytes.NewBufferString(header), func(*image.YCbCr) { t.Error("unexpected frame") }) == nil {
			t.Fatal("accepted invalid or truncated frame")
		}
	}
	// No character in the first row of a binary plane is whitespace to skip.
	data := append([]byte("P5\n2 6\n255\n"), 10, 32, 1, 0, 255, 20, 21, 22, 100, 150, 110, 160)
	err := readYUV(bytes.NewReader(data), func(f *image.YCbCr) {
		if f.Y[0] != 10 || f.Y[1] != 32 || f.YCbCrAt(1, 3) != (color.YCbCr{Y: 22, Cb: 110, Cr: 160}) {
			t.Error("misaligned planes")
		}
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSingleFrameBeforeNextCapture(t *testing.T) {
	ctx, cancel := context.WithCancel(software(t))
	defer cancel()
	if encoderMux() != "avi" {
		t.Skip("minimal FFmpeg requires Annex B delimiters")
	}
	for _, camera := range []bool{false, true} {
		o := Options{Width: 320, Height: 180, FPS: 30, Encoder: "libx264", Bitrate: 1000000}
		// Feed a single frame without EOF. Also exercise the camera
		// rate filter using raw synthetic input, without opening a device.
		args := o.rgbaArgs(image.Pt(o.Width, o.Height))
		if camera {
			args = append(args[:len(args)-len(o.outputArgs(false))], o.outputArgs(true)...)
		}
		received := make(chan []byte, 1)
		done := make(chan error, 1)
		child, stop := context.WithCancel(ctx)
		go func() {
			done <- run(child, Path(), args, func(ctx context.Context, w io.Writer) error {
				if err := writeFrame(w, redImage(o.Width, o.Height)); err != nil {
					return err
				}
				<-ctx.Done()
				return ctx.Err()
			}, func(r io.Reader) error {
				return readUnits(r, func(b []byte) { received <- b })
			})
		}()
		select {
		case b := <-received:
			stop()
			if !independentUnit(b) {
				t.Fatal("not a complete IDR")
			}
		case err := <-done:
			stop()
			t.Fatalf("unexpected early exit, camera=%t: %v", camera, err)
		case <-time.After(3 * time.Second):
			stop()
			t.Fatalf("waited for the next frame, camera=%t", camera)
		}
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	}
}

func TestMultipartUnits(t *testing.T) {
	header := "--GoMeet\r\nContent-Type: video/x-h264\r\nContent-Length: "
	good := header + "5\r\n\r\n\x00\x00\x01\x65\x20\r\n"
	var units [][]byte
	err := readUnits(iotest.OneByteReader(strings.NewReader(good+good)), func(b []byte) { units = append(units, b) })
	if err != nil || len(units) != 2 || !bytes.Equal(units[0], []byte{0, 0, 1, 0x65, 0x20}) {
		t.Fatalf("unexpected units %x: %v", units, err)
	}
	for _, bad := range []string{header + "-1\r\n\r\n", header + "16777217\r\n\r\n", good[:len(good)-1], good[:len(good)-4]} {
		if readUnits(strings.NewReader(bad), func([]byte) { t.Error("accepted invalid part") }) == nil {
			t.Fatal("expected an error")
		}
	}
}
