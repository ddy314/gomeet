//go:build linux

package loopback

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// An isolated server with only a dummy driver and null sink. Optional
// WirePlumber policy and PipeWire-Pulse run without any hardware discovery.
const testServer = `
context.properties = { core.daemon = true core.name = pipewire-0 support.dbus = false }
context.spa-libs = {
    audio.convert.* = audioconvert/libspa-audioconvert
    audio.adapt = audioconvert/libspa-audioconvert
    support.* = support/libspa-support
}
context.modules = [
    { name = libpipewire-module-protocol-native }
    { name = libpipewire-module-metadata }
    { name = libpipewire-module-spa-node-factory }
    { name = libpipewire-module-client-node }
    { name = libpipewire-module-access }
    { name = libpipewire-module-adapter }
    { name = libpipewire-module-link-factory }
    %s
]
context.objects = [
    { factory = spa-node-factory args = { factory.name = support.node.driver node.name = Dummy-Driver priority.driver = 20000 } }
    { factory = adapter args = { factory.name = support.null-audio-sink node.name = Null media.class = Audio/Sink audio.position = [ FL FR ] adapter.auto-port-config = { mode = dsp position = preserve } } }
]
`

func TestIsolatedPipeWire(t *testing.T) {
	if os.Getenv("GOMEET_TEST_PIPEWIRE") != "1" {
		t.Skip("set GOMEET_TEST_PIPEWIRE=1 for isolated PipeWire integration")
	}
	// In CGO-disabled builds Setenv may only update Go's environment,
	// while dlopened PipeWire consults libc. Re-exec with an isolated
	// environment before loading any native library.
	dir := os.Getenv("GOMEET_PRIVATE_PW_TEST")
	pulse := os.Getenv("GOMEET_TEST_PULSE") == "1"
	if dir == "" {
		dir = t.TempDir()
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestIsolatedPipeWire$", "-test.v", "-test.timeout=20s")
		cmd.Env = append(os.Environ(), "GOMEET_PRIVATE_PW_TEST="+dir,
			"XDG_RUNTIME_DIR="+dir, "PIPEWIRE_RUNTIME_DIR="+dir, "PIPEWIRE_REMOTE=pipewire-0",
			"XDG_CONFIG_HOME="+dir, "XDG_STATE_HOME="+dir, "XDG_CACHE_HOME="+dir, "HOME="+dir,
			"DBUS_SESSION_BUS_ADDRESS=unix:path="+filepath.Join(dir, "no-dbus"),
			"DBUS_SYSTEM_BUS_ADDRESS=unix:path="+filepath.Join(dir, "no-system-dbus"),
			"PULSE_RUNTIME_PATH="+dir, "PULSE_SERVER=unix:"+filepath.Join(dir, "native"))
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			t.Fatal(err)
		}
		return
	}
	if os.Getenv("PIPEWIRE_RUNTIME_DIR") != dir || os.Getenv("PIPEWIRE_REMOTE") != "pipewire-0" {
		t.Fatal("expected a private PipeWire runtime")
	}
	if os.Getenv("GOMEET_TEST_NATIVE_PIPEWIRE") == "1" && (os.Getenv("GOMEET_MEDIA") == "cli" || loadPipeWire() == nil) {
		t.Fatal("missing native PipeWire backend")
	}
	var modules string
	if pulse {
		modules = `
    { name = libpipewire-module-session-manager }
    { name = libpipewire-module-client-device }
    { name = libpipewire-module-spa-device-factory }
`
	}
	config := filepath.Join(dir, "synthetic.conf")
	if err := os.WriteFile(config, []byte(fmt.Sprintf(testServer, modules)), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	start := func(cmd *exec.Cmd) {
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	}
	start(exec.CommandContext(ctx, "pipewire", "-c", config))
	for i := 0; ; i++ {
		if _, err := os.Stat(filepath.Join(dir, "pipewire-0")); err == nil {
			break
		}
		if i > 100 {
			t.Fatal("no isolated PipeWire socket")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if pulse {
		t.Setenv("WIREPLUMBER_DEBUG", "0")
		t.Setenv("PIPEWIRE_DEBUG", "0")
		start(exec.CommandContext(ctx, "wireplumber", "-p", "policy"))
		start(exec.CommandContext(ctx, "pipewire-pulse"))
		time.Sleep(400 * time.Millisecond)
	}
	tone := func(name string, hz, pid int) *exec.Cmd {
		data := make([]byte, 48000*10*8)
		for i := 0; i < len(data); i += 8 {
			v := float32(0.25 * math.Sin(2*math.Pi*float64(hz*(i/8))/48000))
			binary.NativeEndian.PutUint32(data[i:], math.Float32bits(v))
			binary.NativeEndian.PutUint32(data[i+4:], math.Float32bits(v))
		}
		props := fmt.Sprintf(`{"node.name":"%s","application.process.id":%d,"adapter.auto-port-config":{"mode":"dsp","position":"preserve"}}`, name, pid)
		var cmd *exec.Cmd
		if pulse && name != "Self" {
			cmd = exec.CommandContext(ctx, "pacat", "--playback", "--device=Null", "--client-name="+name, "--raw", "--format=float32ne", "--rate=48000", "--channels=2", "--latency-msec=20")
		} else {
			target := "0"
			if pulse {
				target = "Null"
			}
			cmd = exec.CommandContext(ctx, "pw-play", "--target", target, "--properties", props,
				"--raw", "--format", "f32", "--rate", "48000", "--channels", "2", "--channel-map", "FL,FR", "-")
		}
		cmd.Stdin = bytes.NewReader(data)
		start(cmd)
		if pulse {
			return cmd // WirePlumber connects playback to Null.
		}
		for _, side := range []string{"FL", "FR"} {
			for i := 0; ; i++ {
				b, err := exec.CommandContext(ctx, "pw-link", name+":output_"+side, "Null:playback_"+side).CombinedOutput()
				if err == nil {
					break
				}
				if i > 30 {
					ports, _ := exec.CommandContext(ctx, "pw-link", "-io").Output()
					t.Fatalf("link: %s %v, ports: %s", b, err, ports)
				}
				time.Sleep(10 * time.Millisecond)
			}
		}
		return cmd
	}
	tone("Self", 1800, os.Getpid())
	if pulse {
		// Have playback running while WirePlumber configures the recorder.
		tone("Existing", 0, 0)
		tone("Existing", 0, 0)
		time.Sleep(100 * time.Millisecond)
	}
	level := func(buf []float32, hz int) float64 {
		var x, y float64
		for i, v := range buf {
			s, c := math.Sincos(2 * math.Pi * float64(hz*i) / 48000)
			x += s * float64(v)
			y += c * float64(v)
		}
		return 2 * math.Hypot(x, y) / float64(len(buf))
	}
	result := make(chan error, 1)
	levels := make(chan [3]float64, 8)
	shareCtx, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		result <- Stream(shareCtx, func(buf []float32) {
			select {
			case levels <- [3]float64{level(buf, 1800), level(buf, 900), level(buf, 1200)}:
			default:
			}
		})
	}()
	waitFor := func(index int) {
		t.Helper()
		stable := 0
		for {
			select {
			case err := <-result:
				ports, _ := exec.Command("pw-link", "-il").Output()
				t.Fatalf("stream: %v (ports: %s)", err, ports)
			case v := <-levels:
				if v[0] > .04 {
					t.Fatalf("self leaked: %v", v)
				}
				// Ignore the fractional block at startup and when the second
				// channel joins. Require three full blocks of the new tone.
				if v[index] > .24 && v[0] < .001 && v[3-index] < .001 {
					stable++
				} else {
					stable = 0
				}
				if stable == 3 {
					t.Logf("tone amplitudes [self, first, second]: %.4f", v)
					return
				}
			}
		}
	}
	first := tone("First", 900, 399991)
	waitFor(1)
	first.Process.Kill()
	time.Sleep(100 * time.Millisecond)
	tone("Second", 1200, 399992)
	waitFor(2)
	stop()
	if err := <-result; err != context.Canceled {
		t.Fatalf("cancel: %v", err)
	}
	links, err := exec.CommandContext(ctx, "pw-link", "-il").Output()
	if err != nil || bytes.Contains(links, []byte("gomeet-share-")) ||
		(pulse && bytes.Count(links, []byte("Existing:output_")) != 4) ||
		bytes.Count(links, []byte("Self:output_")) != 2 || bytes.Count(links, []byte("Second:output_")) != 2 {
		t.Fatalf("unexpected graph after stop: %s, err: %v", links, err)
	}
}
