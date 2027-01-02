package vcodec

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"os"
	"strings"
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

func TestDesktopCadenceDMABuf(t *testing.T) {
	args := gstEncoderChain(Options{Width: 640, Height: 360, FPS: 60, Bitrate: 1200000}, "gl", 60)
	chain := strings.Join(args, " ")
	if !strings.Contains(chain, "video/x-raw(memory:DMABuf),framerate=60/1;video/x-raw(memory:DMABuf),framerate=(fraction)[1/1,60/1] ! glupload") {
		t.Fatal(chain)
	}
}

// Screen portals can advertise a variable cadence (0/1) even on a
// high-refresh monitor. Rate limiting must work without duplicating
// sparse desktop updates or failing negotiation on slow fixed sources.
func TestDesktopCadence(t *testing.T) {
	if os.Getenv("GOMEET_TEST_GSTREAMER") != "1" {
		t.Skip("requires packaged GStreamer")
	}
	e := probeNativeGST(t.Context(), "auto")
	if e == nil || e.native.counts == nil {
		t.Fatal("missing capture diagnostics")
	}
	for _, tc := range []struct {
		input, limit int
		variable     bool
	}{
		{165, 60, true}, {165, 15, true}, {60, 6, true}, {15, 60, true}, {15, 60, false}, {60, 60, false}, {60, 1, true},
	} {
		src := fmt.Sprintf("videotestsrc num-buffers=%d pattern=ball ! video/x-raw,format=BGRx,width=640,height=360,framerate=%d/1 ! queue name=screenqueue ! ", 2*tc.input, tc.input)
		if tc.variable {
			src += "capssetter caps=video/x-raw,framerate=(fraction)0/1,max-framerate=(fraction)165/1 ! "
		}
		o := Options{Width: 640, Height: 360, FPS: tc.limit, Bitrate: 1200000}
		var meter CaptureMeter
		ctx, cancel := context.WithTimeout(WithControl(t.Context(), &Control{Capture: &meter}), 5*time.Second)
		count := 0
		err := e.native.run(ctx, src, o, e.backend, o.gop(), 3*time.Second, func([]byte) { count++ })
		cancel()
		want := 2 * min(tc.input, tc.limit)
		got := [3]int64{meter.counts[0], meter.counts[1], meter.counts[2]}
		t.Logf("%+v buffers=%v encoded=%d", tc, got, count)
		if err != nil || count != want || got != [3]int64{int64(2 * tc.input), int64(2 * tc.input), int64(want)} {
			t.Fatalf("want %d, err=%v", want, err)
		}
	}
}

func TestCaptureRates(t *testing.T) {
	var m CaptureMeter
	mode := "cuda"
	var input uint32 = 330
	detach := m.attach(mode, func(n *uint32) { *n = input })
	m.counts = [4]int64{0, 155, 120, 16}
	if got := m.Rates(2 * time.Second); got != (CaptureRates{Mode: "cuda", Input: 165, Queued: 78, Selected: 60, Repeated: 8}) {
		t.Fatal(got)
	}
	if got := m.Rates(time.Second); got != (CaptureRates{Mode: "cuda"}) {
		t.Fatal(got)
	}
	// No pull/emit has completed, but the source keeps producing.
	input += 142
	if got := m.Rates(time.Second); got.Input != 142 || got.Selected != 0 {
		t.Fatal(got)
	}
	detach()
	if got := m.Rates(time.Second); got != (CaptureRates{}) {
		t.Fatal(got)
	}
}

// While the output callback is blocked, the leaky raw queue should keep
// taking live input. Counter reads must not depend on another encoded AU.
func TestDesktopCadenceBlockedOutput(t *testing.T) {
	if os.Getenv("GOMEET_TEST_GSTREAMER") != "1" {
		t.Skip("requires packaged GStreamer")
	}
	e := probeNativeGST(t.Context(), "auto")
	if e == nil || e.native.counts == nil {
		t.Fatal("missing capture diagnostics")
	}
	var meter CaptureMeter
	ctx, cancel := context.WithTimeout(WithControl(t.Context(), &Control{Capture: &meter}), 5*time.Second)
	defer cancel()
	src := "videotestsrc is-live=true pattern=ball ! video/x-raw,format=BGRx,width=640,height=360,framerate=60/1 ! queue name=screenqueue max-size-buffers=1 max-size-time=0 max-size-bytes=0 leaky=downstream ! "
	o := Options{Width: 640, Height: 360, FPS: 60, Bitrate: 1200000}
	var stalled CaptureRates
	frames := 0
	e.native.run(ctx, src, o, e.backend, o.gop(), 3*time.Second, func([]byte) {
		frames++
		switch frames {
		case 1:
			// Let any raw buffer already in flight reach the encoder.
			time.Sleep(80 * time.Millisecond)
			meter.Rates(time.Second)
			time.Sleep(320 * time.Millisecond)
			stalled = meter.Rates(320 * time.Millisecond)
		case 12:
			cancel()
		}
	})
	t.Logf("during blocked emit: %+v", stalled)
	if frames != 12 || stalled.Input == 0 || stalled.Queued != 0 || stalled.Mode != e.backend {
		t.Fatal("expected continuing raw input during backpressure")
	}
	if meter.Rates(time.Second) != (CaptureRates{}) {
		t.Fatal("native meter still active after close")
	}
}
