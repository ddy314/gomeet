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

func TestGPUFilters(t *testing.T) {
	for _, enc := range []string{"h264_nvenc", "h264_vaapi"} {
		t.Run(enc, func(t *testing.T) {
			o := Options{Width: 320, Height: 180, FPS: 30, Bitrate: 1000000, Encoder: enc, gpuFilters: true}
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			if !o.probe(ctx, Path(), false) {
				t.Skip("GPU pipeline unavailable")
			}
			for _, camera := range []bool{false, true} {
				format := "rgba"
				if camera {
					if !o.probe(ctx, Path(), true) {
						t.Log("GPU pad unavailable")
						continue
					}
					format = "yuv420p"
				}
				args := append(o.deviceArgs(), "-loglevel", "error", "-f", "lavfi", "-i", "color=red:size=640x480:rate=30,format="+format, "-frames:v", "3")
				units := make(chan []byte, 4)
				err := run(ctx, Path(), append(args, o.outputArgs(camera)...), nil, func(r io.Reader) error {
					return readUnits(r, func(b []byte) { units <- b })
				})
				close(units)
				if err != nil || len(units) != 3 {
					t.Fatalf("camera=%t: got %d units, %v", camera, len(units), err)
				}
				want := image.Pt(240, 180)
				if camera {
					want.X = 320
				}
				n := 0
				err = Decode(ctx, units, func(img *image.RGBA) {
					n++
					c := img.RGBAAt(120, 90)
					if img.Rect.Size() != want || c.R < 220 || c.B > 30 || c.G > 30 || (camera && img.RGBAAt(5, 90).R > 20) {
						t.Errorf("camera=%t: unexpected image %v, center %v", camera, img.Rect, c)
					}
				})
				if err != nil || n != 3 {
					t.Fatalf("decoded %d frames, %v", n, err)
				}
			}
		})
	}
}

func BenchmarkGPUEncode(b *testing.B) {
	for _, dims := range [][2]int{{1080, 1080}, {1440, 1440}, {1440, 1080}} {
		size := image.Pt(dims[1]*16/9, dims[1])
		src := image.Pt(dims[0]*16/9, dims[0])
		for _, enc := range []string{"h264_nvenc", "h264_vaapi"} {
			for _, gpu := range []bool{true, false} {
				b.Run(fmt.Sprintf("%dp-%dp/%s/gpuFilters=%t", src.Y, size.Y, enc, gpu), func(b *testing.B) {
					o := Options{Width: size.X, Height: size.Y, FPS: 60, Bitrate: 6200000, Encoder: enc, gpuFilters: gpu}
					if !o.probe(b.Context(), Path(), false) {
						b.Skip("pipeline unavailable")
					}
					frame := redImage(src.X, src.Y)
					count := 0
					args := o.rgbaArgs(src)
					feed := func(ctx context.Context, w io.Writer) error {
						for i := range b.N {
							// A moving horizontal band over a static surface.
							row := frame.Pix[(i%src.Y)*frame.Stride:][:frame.Stride]
							for j := 0; j < len(row); j += 4 {
								row[j+1] ^= 255
							}
							if err := writeFrame(w, frame); err != nil {
								return err
							}
						}
						return nil
					}
					b.ResetTimer()
					err := run(b.Context(), Path(), args, feed, func(r io.Reader) error {
						return readUnits(r, func([]byte) { count++ })
					})
					if err != nil || count != b.N {
						b.Fatalf("%d frames: %v", count, err)
					}
					b.ReportMetric(float64(count)/b.Elapsed().Seconds(), "frames/s")
				})
			}
		}
	}
}

func TestDesktopGraph(t *testing.T) {
	for _, test := range []struct {
		enc   string
		size  image.Point
		chain string
	}{
		{"h264_nvenc", image.Pt(1920, 1080), "bgra,setsar=1"},
		{"h264_amf", image.Pt(1920, 1200), "scale_d3d11=width=1728:height=1080:format=nv12"},
		{"h264_qsv", image.Pt(2560, 1440), "hwmap=derive_device=qsv:mode=read+direct,scale_qsv=w=1920:h=1080:format=nv12"},
	} {
		o := Options{Width: 1920, Height: 1080, FPS: 60, Bitrate: 4600000, Encoder: test.enc}
		args := strings.Join(desktopArgs(o, 2, test.size), " ")
		for _, want := range []string{"-init_hw_device d3d11va=screen:0 -filter_hw_device screen", "ddagrab=output_idx=2:framerate=60", test.chain, "-map [desktop] -c:v " + test.enc} {
			if !strings.Contains(args, want) {
				t.Errorf("missing %q in %q", want, args)
			}
		}
		if strings.Contains(args, "hwdownload") || strings.Contains(args, "pipe:0") {
			t.Fatal("desktop readback")
		}
	}
}

func TestGPUCameraMJPEG(t *testing.T) {
	for _, enc := range []string{"h264_nvenc", "h264_vaapi"} {
		t.Run(enc, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			o := Options{Width: 320, Height: 180, FPS: 30, Bitrate: 1000000, Encoder: enc, gpuFilters: true}
			if !o.probe(ctx, Path(), true) {
				t.Skip("GPU camera pipeline unavailable")
			}
			data, err := command(ctx, Path(), "-loglevel", "error", "-f", "lavfi", "-i", "color=red:size=640x480:rate=30", "-frames:v", "12", "-c:v", "mjpeg", "-pix_fmt", "yuvj420p", "-f", "mjpeg", "pipe:1").Output()
			if err != nil {
				t.Skip("MJPEG fixture unavailable")
			}
			args := append(o.deviceArgs(), "-loglevel", "error", "-f", "mjpeg", "-framerate", "30")
			args = append(args, o.mjpegArgs()...)
			args = append(args, "-i", "pipe:0", "-frames:v", "10")
			args = append(args, o.filteredArgs(o.gpuScale(true, true))...)
			var units [][]byte
			err = run(ctx, Path(), args, func(ctx context.Context, w io.Writer) error {
				_, err := io.Copy(w, bytes.NewReader(data))
				return err
			}, func(r io.Reader) error {
				return readUnits(r, func(b []byte) { units = append(units, b) })
			})
			if err != nil {
				t.Skipf("MJPEG hardware decoding unavailable: %v", err)
			}
			if len(units) != 10 {
				t.Fatalf("expected 10 units, got %d", len(units))
			}
			input := make(chan []byte, 1)
			input <- units[0]
			close(input)
			n := 0
			err = Decode(ctx, input, func(img *image.RGBA) {
				n++
				c := img.RGBAAt(160, 90)
				if c.R < 220 || c.G > 30 || c.B > 30 || img.RGBAAt(8, 90).R > 20 {
					t.Errorf("bad MJPEG conversion, center %v, edge %v", c, img.RGBAAt(8, 90))
				}
			})
			if n != 1 || err != nil {
				t.Fatalf("bad MJPEG keyframe: %d, %v", n, err)
			}
		})
	}
}

func TestEncoderOverride(t *testing.T) {
	t.Setenv("GOMEET_VIDEO_ENCODER", "bogus")
	if PreferredEncoder() != "auto" {
		t.Fatal("invalid override should use auto")
	}
	t.Setenv("GOMEET_VIDEO_ENCODER", " H264_VAAPI ")
	o := Options{}
	if err := o.normalize(); err != nil || o.Encoder != "h264_vaapi" {
		t.Fatalf("encoder %q: %v", o.Encoder, err)
	}
	o = Options{Encoder: "libx264"}
	if err := o.normalize(); err != nil || o.Encoder != "libx264" {
		t.Fatal("explicit encoder must override environment")
	}
}
