package vcodec

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"os"
	"testing"
	"time"
)

func TestPipeWireProbe(t *testing.T) {
	t.Setenv("GOMEET_VIDEO_ENCODER", "libx264")
	if p := ProbePipeWire(t.Context()); p != nil {
		t.Fatal("software encoding must keep compatibility capture")
	}
	if os.Getenv("GOMEET_TEST_GSTREAMER") != "1" {
		return
	}
	t.Setenv("GOMEET_VIDEO_ENCODER", "auto")
	p := ProbePipeWire(t.Context())
	if p == nil {
		t.Fatal("no usable hardware pipeline for PipeWire")
	}
	t.Log("GStreamer hardware pipeline:", p.backend)
}

func TestNativeCameraPath(t *testing.T) {
	for _, s := range []string{"/dev/video0 ! fakesink", "/dev/video1\x00", "/dev/audio0", "/dev/video-1"} {
		if videoDevice.MatchString(s) {
			t.Fatalf("accepted invalid camera path %q", s)
		}
	}
	if !videoDevice.MatchString("/dev/video21") {
		t.Fatal("invalid V4L2 device matcher")
	}
}

func TestNativeGstControls(t *testing.T) {
	if os.Getenv("GOMEET_TEST_GSTREAMER") != "1" {
		t.Skip("requires libgomeet-gst.so and GStreamer plugins")
	}
	t.Setenv("PATH", t.TempDir())
	e := probeNativeGST(t.Context(), "auto")
	if e == nil {
		t.Fatal("in-process GStreamer unavailable")
	}
	t.Log("pipeline", e.backend)
	var ctl Control
	ctx, cancel := context.WithTimeout(WithControl(t.Context(), &ctl), 8*time.Second)
	defer cancel()
	src := "videotestsrc num-buffers=120 is-live=true pattern=ball ! video/x-raw,format=BGRx,width=1920,height=1080,framerate=60/1 ! "
	o := Options{Width: 1920, Height: 1080, FPS: 60, Bitrate: 4600000}
	frames, key := 0, 0
	start := time.Now()
	err := e.native.run(ctx, src, o, e.backend, 120, 3*time.Second, func(au []byte) {
		frames++
		if frames == 25 && !ctl.Apply(Update{Bitrate: 2600000, Key: true}) {
			t.Error("control listener missing")
		}
		if frames > 25 && key == 0 && independentUnit(au) {
			key = frames
		}
	})
	t.Logf("frames=%d IDR request=25 next IDR=%d elapsed=%s", frames, key, time.Since(start))
	if err != nil || frames != 120 || key < 26 || key > 36 || ctl.Apply(Update{Key: true}) {
		t.Fatalf("failed live update: %v", err)
	}
}

func TestV4L2JPEG(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 64, 32))
	draw.Draw(src, src.Bounds(), image.NewUniform(color.RGBA{R: 255, A: 255}), image.Point{}, draw.Src)
	var b bytes.Buffer
	if err := jpeg.Encode(&b, src, nil); err != nil {
		t.Fatal(err)
	}
	for _, w := range []int{32, 64} {
		im := image.NewRGBA(image.Rect(0, 0, w, 32))
		n := copy(im.Pix, b.Bytes())
		if cameraJPEG(im, n) != (w == 64) {
			t.Fatal("accepted inconsistent MJPEG geometry")
		}
		if w == 64 && im.Pix[0] < 245 {
			t.Fatal("JPEG conversion failed")
		}
		if cameraJPEG(im, 8) {
			t.Fatal("accepted invalid MJPEG")
		}
	}
}
