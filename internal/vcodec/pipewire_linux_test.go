package vcodec

import (
	"os"
	"testing"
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
