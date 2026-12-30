package vcodec

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"io"
	"strings"
	"testing"
	"time"
)

func sampleUnits(t testing.TB, size string, n int) [][]byte {
	t.Helper()
	data, err := command(t.Context(), Path(), "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=s="+size+":r=60", "-frames:v", fmt.Sprint(n), "-c:v", "libx264", "-preset", "ultrafast", "-tune", "zerolatency", "-threads", "4", "-x264-params", "aud=1:keyint=60", "-f", "h264", "pipe:1").Output()
	if err != nil {
		t.Fatal(err)
	}
	var units [][]byte
	if err := readUnits(bytes.NewReader(data), func(b []byte) { units = append(units, b) }); err != nil || len(units) != n {
		t.Fatalf("got %d units, want %d: %v", len(units), n, err)
	}
	return units
}

func TestDecodeVideo(t *testing.T) {
	ctx := software(t)
	units := append(sampleUnits(t, "320x180", 3), sampleUnits(t, "3840x2160", 1)...)
	for _, choice := range []string{"auto", "software", "d3d11va"} {
		t.Run(choice, func(t *testing.T) {
			t.Setenv("GOMEET_VIDEO_DECODER", choice)
			in := make(chan []byte, len(units))
			for _, b := range units {
				in <- b
			}
			close(in)
			n := 0
			err := DecodeVideo(ctx, in, func(f *NV12) {
				defer f.Release()
				size := image.Pt(320, 180)
				if n == 3 {
					size = image.Pt(maxWidth, maxHeight)
				}
				t.Logf("%s %dx%d", f.Decoder, f.Width, f.Height)
				if f.YCbCr().Rect.Size() != size || f.YCbCr().Cb[2] != f.UV[4] || f.YCbCr().Cr[2] != f.UV[5] {
					t.Error("incorrect NV12 geometry or chroma")
				}
				if choice == "software" && f.Decoder != "software" {
					t.Error("ignored software selection")
				}
				n++
			}, func(*image.YCbCr) { t.Error("unexpected planar fallback") }, func(*image.RGBA) { t.Error("unexpected RGBA fallback") })
			if err != nil || n != len(units) {
				t.Fatalf("decoded %d frames: %v", n, err)
			}
		})
	}
}

func TestLiveNV12(t *testing.T) {
	ctx, cancel := context.WithCancel(software(t))
	defer cancel()
	in := make(chan []byte, 2)
	for _, b := range sampleUnits(t, "320x180", 2) {
		in <- b
	}
	done := make(chan error, 1)
	go func() {
		done <- DecodeVideo(ctx, in, func(f *NV12) { defer f.Release(); cancel() }, func(*image.YCbCr) {}, func(*image.RGBA) {})
	}()
	select {
	case err := <-done:
		if err != context.Canceled {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no live NV12 frame")
	}
}

func TestNV12Bounds(t *testing.T) {
	for _, data := range []string{"RIFFxxxxAVI LISTxxxxmovi", "RIFFxxxxAVI JUNKxxxx", "RIFFxxxxAVI strf\x28\x00\x00\x00" + strings.Repeat("\xff", 40)} {
		if readNV12(strings.NewReader(data), "", func(*NV12) { t.Error("unexpected frame") }) == nil {
			t.Error("accepted invalid stream")
		}
	}
}

func BenchmarkReceive(b *testing.B) {
	for _, size := range []string{"1920x1080", "2560x1440"} {
		units := sampleUnits(b, size, 420)
		for _, mode := range append(decoderOrder(), "pgmyuv") {
			b.Run(size+"/"+mode, func(b *testing.B) {
				n := 0
				for b.Loop() {
					in := make(chan []byte, len(units))
					for _, unit := range units {
						in <- unit
					}
					close(in)
					err := decodeStream(b.Context(), in, []string{mode}, func(_ string, r io.Reader, _ func()) error {
						if mode == "pgmyuv" {
							return readYUV(r, func(*image.YCbCr) { n++ })
						}
						return readNV12(r, mode, func(*NV12) { n++ })
					})
					if err != nil {
						if mode != "software" && mode != "pgmyuv" && n == 0 {
							b.Skipf("unavailable hardware: %v", err)
						}
						b.Fatal(err)
					}
				}
				if n != len(units)*b.N {
					b.Fatalf("decoded %d frames", n)
				}
				b.ReportMetric(float64(n)/b.Elapsed().Seconds(), "fps")
			})
		}
	}
}

// Simulate a device rejecting a complete GOP after consuming it, and a
// device failing after presentation while a new resolution is pending.
func TestDecodeRetry(t *testing.T) {
	ctx := software(t)
	units := append(sampleUnits(t, "320x180", 2), sampleUnits(t, "640x360", 1)...)
	for _, present := range []bool{false, true} {
		in := make(chan []byte, len(units))
		for _, unit := range units {
			in <- unit
		}
		close(in)
		var widths []int
		err := decodeStream(ctx, in, []string{"software", "pgmyuv"}, func(mode string, r io.Reader, ready func()) error {
			if mode == "software" {
				err := readNV12(r, mode, func(f *NV12) {
					defer f.Release()
					if present {
						ready()
						widths = append(widths, f.Width)
					}
				})
				if err != nil {
					t.Error(err)
				}
				return io.ErrUnexpectedEOF
			}
			return readYUV(r, func(f *image.YCbCr) { ready(); widths = append(widths, f.Rect.Dx()) })
		})
		if err != nil || fmt.Sprint(widths) != "[320 320 640]" {
			t.Fatalf("present=%v widths=%v err=%v", present, widths, err)
		}
	}
}

func TestNV12Retention(t *testing.T) {
	free := make(chan []byte, 1)
	pix := []byte{1, 2, 3, 4, 5, 6}
	f := &NV12{Width: 2, Height: 2, Y: pix[:4:4], UV: pix[4:], pixels: pix, free: free}
	f.refs.Store(1)
	if !f.Retain() {
		t.Fatal("could not acquire display frame")
	}
	snapshot := f.YCbCr()
	f.Release()
	if len(free) != 0 {
		t.Fatal("reused visible pixels")
	}
	f.Release()
	if len(free) != 1 || f.Retain() {
		t.Fatal("reclaimed frame reacquired")
	}
	clear(<-free)
	if snapshot.Y[0] != 1 || snapshot.Cb[0] != 5 {
		t.Fatal("changed escaped planar snapshot")
	}
}
