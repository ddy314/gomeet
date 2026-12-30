package voice

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"math/rand/v2"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ddy314/gomeet/internal/vcodec"
)

// Opt in explicitly. The full matrix includes a sustained CUDA workload.
//
//	GOMEET_TEST_REALTIME=1 GOMEET_REALTIME_FRAMES=300 go test -count=1 -v \
//	  -run '^TestVoiceRealtime$/(idle|screen|stress)/(stable|ssm)/personal/(cpu|gpu)$' ./internal/voice
//
// Set GOMEET_VOICE_PYTHON to a Python executable with CUDA PyTorch for stress.
func TestVoiceRealtime(t *testing.T) {
	if os.Getenv("GOMEET_TEST_REALTIME") != "1" {
		t.Skip("set GOMEET_TEST_REALTIME=1 and select loads with -run")
	}
	n, err := strconv.Atoi(cmp.Or(os.Getenv("GOMEET_REALTIME_FRAMES"), "300"))
	if err != nil || n < 200 {
		t.Fatal("GOMEET_REALTIME_FRAMES must be at least 200")
	}
	for _, load := range []string{"idle", "screen", "stress"} {
		t.Run(load, func(t *testing.T) {
			var work atomic.Uint64
			switch load {
			case "screen":
				screenLoopback(t, &work)
			case "stress":
				cudaLoad(t, &work)
			}
			for _, mode := range []string{"personal", "generic"} {
				for _, model := range []string{"stable", "ssm"} {
					for _, backend := range []string{"cpu", "gpu"} {
						t.Run(model+"/"+mode+"/"+backend, func(t *testing.T) {
							measureRealtime(t, n, model, mode, backend, load, &work)
						})
					}
				}
			}
		})
	}
}

func measureRealtime(t *testing.T, n int, model, mode, backend, load string, work *atomic.Uint64) {
	var p *Profile
	if mode == "personal" {
		p = testProfile(t)
	}
	gpu := backend == "gpu"
	s := NewModel(p, gpu, model == "ssm")
	if s == nil {
		t.Fatal("failed to create stream")
	}
	defer s.Close()
	if (s.ssm != nil) != (model == "ssm") {
		t.Fatal("requested model unavailable", model)
	}

	const period = 20 * time.Millisecond
	// Warm the driver at the real packet cadence. A timeout may permanently
	// disable a worker. Keep that visible even when it happens on startup.
	warmStart := time.Now()
	for i := 0; i < 250; i++ {
		time.Sleep(time.Until(warmStart.Add(time.Duration(i) * period)))
		f := testFrame(i - 25)
		s.Apply(&f)
		st := s.Stats()
		if i >= 24 && (!gpu || st.GPU > 0 || st.Timeouts > 0) {
			break
		}
	}
	warm := s.Stats()
	t.Logf("warmup frames=%d gpu=%d cpu=%d timeouts=%d", warm.Frames, warm.GPU, warm.Frames-warm.GPU, warm.Timeouts)
	rng := rand.New(rand.NewPCG(1, 573))
	times := make([]time.Duration, 0, n)
	var previous [2 * hop]float32
	var missed, overrun, dropped, missing, duplicate, invalid int
	before := work.Load()
	start := time.Now()
	last := warm
	for i := 0; i < n; i++ {
		// Independent release times expose late wakeups. Skip stale input
		// slots rather than catching up in a burst or losing ticker events.
		due := start.Add(time.Duration(i+1) * period)
		frame := testFrame(i)
		for k := range frame {
			frame[k] += .025 * float32(rng.NormFloat64())
		}
		source := frame
		time.Sleep(time.Until(due))
		begin := time.Now()
		if !begin.Before(due.Add(period)) {
			dropped++
			continue
		}
		hops := s.hops
		s.Apply(&frame)
		end := time.Now()
		times = append(times, end.Sub(begin))
		if end.After(due.Add(period)) {
			missed++
		}
		if end.Sub(begin) > period {
			overrun++
		}
		current := s.Stats()
		if s.hops != hops+2 {
			t.Fatalf("frame %d advanced the filter by %d hops, expected 2", i, s.hops-hops)
		}
		if current.Frames != last.Frames+1 || current.GPU-last.GPU > 1 || current.Timeouts-last.Timeouts > 1 {
			t.Fatalf("unexpected frame accounting: %+v -> %+v", last, current)
		}
		last = current
		if frame == source || frame == [2 * hop]float32{} {
			missing++
		}
		if frame == previous {
			duplicate++
		}
		previous = frame
		for _, v := range frame {
			if !(v >= -1 && v <= 1) {
				invalid++
				break
			}
		}
	}
	elapsed := time.Since(start)
	progress := work.Load() - before
	if load != "idle" {
		unit := "decoded_frames"
		if load == "stress" {
			unit = "cuda_matmuls"
		}
		t.Logf("%s=%d rate=%.2f/s", unit, progress, float64(progress)/elapsed.Seconds())
		if progress == 0 {
			t.Error("background load made no progress")
		}
		// One sample outside the timed loop. Multiple GPUs are listed by name.
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		if out, err := exec.CommandContext(ctx, "nvidia-smi", "--query-gpu=name,utilization.gpu,utilization.encoder,utilization.decoder", "--format=csv,noheader").Output(); err == nil {
			t.Logf("end sample (device, GPU, encoder, decoder): %s", strings.TrimSpace(string(out)))
		}
	}
	completed, accepted := last.Frames-warm.Frames, last.GPU-warm.GPU
	fallback := uint64(0)
	if gpu {
		fallback = completed - accepted
	}
	t.Logf("scheduled=%d applied=%d gpu=%d cpu=%d fallback=%d timeouts=%d dropped=%d unprocessed=%d repeated=%d invalid=%d apply_over_20ms=%d deadline_misses=%d delay_samples=%d",
		n, completed, accepted, completed-accepted, fallback, last.Timeouts-warm.Timeouts, dropped, missing, duplicate, invalid, overrun, missed+dropped, Delay)
	if completed == 0 || invalid+missing+duplicate != 0 || !gpu && accepted != 0 {
		t.Error("unexpected PCM output or backend")
	}
	if gpu && last.GPU == 0 && last.Timeouts == 0 {
		t.Error("GPU never dispatched a frame, check OpenCL availability")
	}
	if len(times) > 0 {
		slices.Sort(times)
		q := func(p int) time.Duration { return times[(p*len(times)-1)/100] }
		t.Logf("Apply p50=%v p95=%v p99=%v max=%v", q(50), q(95), q(99), q(100))
	}
}

// Exercise the normal RGBA -> H.264 -> NV12 pipeline without opening a
// camera, capturing a real screen, rendering, or joining a meeting.
func screenLoopback(t *testing.T, work *atomic.Uint64) {
	encoder := vcodec.PreferredEncoder()
	if encoder == "auto" {
		encoder = "h264_nvenc"
	}
	if encoder == "libx264" {
		t.Fatal("screen load requires a hardware encoder")
	}
	o := vcodec.Options{Width: 2560, Height: 1440, FPS: 60, Bitrate: 6200000, Encoder: encoder}
	var scene [2]*image.RGBA
	for i := range scene {
		f := image.NewRGBA(image.Rect(0, 0, o.Width, o.Height))
		draw.Draw(f, f.Rect, image.NewUniform(color.RGBA{23, 44, 77, 255}), image.Point{}, draw.Src)
		draw.Draw(f, image.Rect(256+i*16, 250, 1560+i*16, 930), image.White, image.Point{}, draw.Src)
		scene[i] = f
	}
	ctx, stop := context.WithCancelCause(t.Context())
	var wg sync.WaitGroup
	t.Cleanup(func() {
		stop(nil)
		wg.Wait()
		if err := context.Cause(ctx); !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	})
	frames := make(chan *image.RGBA, 1)
	units := make(chan []byte, 3)
	wg.Go(func() {
		tick := time.NewTicker(time.Second / time.Duration(o.FPS))
		defer tick.Stop()
		for i := 0; ; i++ {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				select {
				case frames <- scene[i%2]:
				default: // at most one queued immutable image
				}
			}
		}
	})
	wg.Go(func() {
		stop(vcodec.Encode(ctx, o, frames, func(b []byte) {
			select {
			case units <- b:
			case <-ctx.Done():
			}
		}))
	})
	ready := make(chan string, 1)
	wg.Go(func() {
		bad := errors.New("expected 1440p hardware decode")
		stop(vcodec.DecodeVideo(ctx, units, func(f *vcodec.NV12) {
			defer f.Release()
			if f.Width != o.Width || f.Height != o.Height || f.Decoder == "software" {
				stop(bad)
				return
			}
			if work.Add(1) == 10 {
				ready <- f.Decoder
			}
		}, func(*image.YCbCr) { stop(bad) }, func(*image.RGBA) { stop(bad) }))
	})
	select {
	case decoder := <-ready:
		t.Logf("synthetic 1440p60 encoder=%s decoder=%s", encoder, decoder)
	case <-ctx.Done():
		t.Fatal(context.Cause(ctx))
	case <-time.After(15 * time.Second):
		t.Fatal("no video output")
	}
}

func cudaLoad(t *testing.T, work *atomic.Uint64) {
	python := cmp.Or(os.Getenv("GOMEET_VOICE_PYTHON"), "python3")
	cmd := exec.CommandContext(t.Context(), python, "-u", "../../scripts/voice/stress.py")
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	t.Cleanup(func() { <-done })
	ready := make(chan string, 1)
	go func() {
		lines := bufio.NewScanner(out)
		for lines.Scan() {
			name, value, ok := strings.Cut(lines.Text(), "\t")
			n, err := strconv.ParseUint(value, 10, 64)
			if !ok || err != nil {
				continue
			}
			if work.Swap(n) == 0 {
				ready <- name
			}
		}
		err := cmd.Wait()
		if t.Context().Err() == nil {
			t.Errorf("CUDA load exited early: %v", err)
		}
		done <- err
		close(done)
	}()
	select {
	case name := <-ready:
		t.Logf("CUDA stress device=%s", name)
	case err := <-done:
		t.Fatal("CUDA stress failed", err)
	case <-time.After(30 * time.Second):
		t.Fatalf("CUDA stress failed to start with %q", python)
	}
}
