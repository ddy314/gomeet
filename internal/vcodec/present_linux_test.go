package vcodec

import (
	"os"
	"testing"
	"time"
)

// Exercise the real native program with Vulkan disabled in the child.
// A failed probe must leave GoMeet's fullscreen view and decoder alive.
func TestPresenterWithoutVulkan(t *testing.T) {
	if os.Getenv("GOMEET_PROBE_PRESENT") != "1" {
		t.Skip("requires the native helper and a test display")
	}
	units := sampleUnits(t, "1280x720", 30)
	t.Setenv("VK_DRIVER_FILES", "/nonexistent/gomeet.json")
	t.Setenv("VK_ICD_FILENAMES", "/nonexistent/gomeet.json")
	p := NewPresenter(t.Context())
	if p == nil {
		t.Fatal("default probe not enabled")
	}
	defer p.Cancel()
	done := make(chan bool, 1)
	go func() { done <- p.Run() }()
	tick := time.NewTicker(time.Second / 30)
	defer tick.Stop()
	for i := 0; i < 180; i++ {
		select {
		case user := <-done:
			if user || p.direct.Load() || p.Submit(units[0], true) {
				t.Fatal("unsupported device took over fullscreen")
			}
			return
		case <-tick.C:
			if p.Submit(units[i%30], i%30 == 0) {
				t.Fatal("invalid GPU handoff")
			}
		}
	}
	t.Fatal("unsupported viewer did not exit")
}
