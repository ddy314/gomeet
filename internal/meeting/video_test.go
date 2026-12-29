package meeting

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/draw"
	"math"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ddy314/gomeet/internal/capture"
	"github.com/ddy314/gomeet/internal/relay"
	"github.com/ddy314/gomeet/internal/relaytest"
	"github.com/ddy314/gomeet/internal/vcodec"
)

func paintFrames(ctx context.Context, fps int, size image.Point, camera bool, emit func(*image.RGBA)) {
	// Rotate immutable full-sized inputs without benchmarking the test generator.
	var frames [6]*image.RGBA
	for i := range frames {
		img := image.NewRGBA(image.Rectangle{Max: size})
		col := color.RGBA{R: 210, G: 36, B: 48, A: 255}
		if camera {
			col = color.RGBA{R: 24, G: 48, B: 214, A: 255}
		}
		draw.Draw(img, img.Rect, image.NewUniform(col), image.Point{}, draw.Src)
		x := i * size.X / len(frames)
		draw.Draw(img, image.Rect(x, 100, x+40, 240), image.White, image.Point{}, draw.Src)
		frames[i] = img
	}
	ticker := time.NewTicker(time.Second / time.Duration(fps))
	defer ticker.Stop()
	for i := 0; ; i++ {
		emit(frames[i%len(frames)])
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func testVideoCall(t *testing.T, server relay.Endpoint, quality Quality) {
	if !vcodec.Available() {
		t.Skip("requires local FFmpeg")
	}
	opt := options(screen, quality, 1, false)
	size := image.Pt(opt.Width, opt.Height)
	var starts atomic.Int32
	stopped := make(chan struct{}, 1)
	a := start(t, Config{Create: true, Server: server, Name: "A"}, 450, 900, func(s *Session) {
		s.capture = func(ctx context.Context, _ capture.Source, fps int, emit func(*image.RGBA)) error {
			paintFrames(ctx, fps, size, false, emit)
			return ctx.Err()
		}
		s.loopback = func(ctx context.Context, emit func([]float32)) error {
			starts.Add(1)
			defer func() { stopped <- struct{}{} }()
			var pcm [frameSize]float32
			for i := range pcm {
				pcm[i] = .18 * float32(math.Sin(2*math.Pi*750*float64(i)/sampleRate))
			}
			tick := time.NewTicker(frameTime)
			defer tick.Stop()
			for {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-tick.C:
					emit(pcm[:480])
					emit(pcm[480:])
				}
			}
		}
		s.encode = func(ctx context.Context, o vcodec.Options, frames <-chan *image.RGBA, emit func([]byte)) error {
			o.Encoder = "libx264"
			if o.Camera {
				input := make(chan *image.RGBA, 1)
				frames = input
				go paintFrames(ctx, o.FPS, image.Pt(640, 360), true, func(img *image.RGBA) {
					select {
					case input <- img:
					case <-ctx.Done():
					}
				})
			}
			return vcodec.Encode(ctx, o, frames, emit)
		}
	})
	defer a.stop(t)
	first := a.wait(t, func(s State) bool { return s.Self.Muted })
	b := start(t, Config{Server: server, Name: "B", Input: first.Invite.Code, MicOn: true}, 900, 750)
	defer b.stop(t)
	a.waitAudio(t)
	a.Share(capture.Source{}, quality, false)
	screenOnly := b.wait(t, func(s State) bool { return len(s.Others) == 1 && s.Others[0].Screen != nil })
	pic := screenOnly.Others[0].Screen
	waitFrame(t, pic, false)
	if starts.Load() != 0 || b.heard.Load() != 0 {
		t.Fatal("unrequested computer sound")
	}
	if quality != Smooth {
		measureFrames(t, pic, size)
	}
	a.ShareSound(true)
	b.wait(t, func(s State) bool {
		return len(s.Others) == 1 && s.Others[0].ComputerSound && s.Others[0].Screen == pic && s.Others[0].Muted
	})
	b.waitAudio(t)
	a.ShareSound(false)
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("turning off sound did not stop capture")
	}
	b.wait(t, func(s State) bool {
		return len(s.Others) == 1 && !s.Others[0].ComputerSound && s.Others[0].Screen == pic && s.Others[0].Muted
	})
	waitFrame(t, pic, false)
	a.StopShare()
	b.wait(t, func(s State) bool { return len(s.Others) == 1 && s.Others[0].Screen == nil })
	a.Share(capture.Source{}, quality, true)
	a.Camera(true)
	shared := b.wait(t, func(s State) bool {
		return len(s.Others) == 1 && s.Others[0].ComputerSound && s.Others[0].Screen != nil && s.Others[0].Camera != nil
	})
	if !shared.Others[0].Muted {
		t.Fatal("sharing opened the microphone")
	}
	b.waitAudio(t)
	a.waitAudio(t)
	waitFrame(t, shared.Others[0].Screen, false)
	waitFrame(t, shared.Others[0].Camera, true)
	a.StopShare()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("capture survived stop")
	}
	b.wait(t, func(s State) bool {
		return len(s.Others) == 1 && !s.Others[0].ComputerSound && s.Others[0].Screen == nil && s.Others[0].Camera != nil
	})
	a.Camera(false)
	b.wait(t, func(s State) bool { return len(s.Others) == 1 && s.Others[0].Camera == nil })
	time.Sleep(300 * time.Millisecond)
	last := b.heard.Load()
	time.Sleep(180 * time.Millisecond)
	if last != b.heard.Load() || starts.Load() != 2 {
		t.Fatal("computer audio continued after sharing")
	}
	a.waitAudio(t)
}

func waitFrame(t *testing.T, pic *Picture, cam bool) {
	t.Helper()
	until := time.Now().Add(8 * time.Second)
	for time.Now().Before(until) {
		if pic.Failed() {
			t.Fatal("decoder failed")
		}
		if f := pic.YUV(); f != nil {
			// Sample below the moving white stripe at every negotiated resolution.
			pixel := color.RGBAModel.Convert(f.At(f.Rect.Dx()/2, 7*f.Rect.Dy()/8)).(color.RGBA)
			if cam && pixel.B > 170 && pixel.R < 70 || !cam && pixel.R > 170 && pixel.B < 70 {
				return
			}
			t.Fatal("wrong source", pixel)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("no decoded frame camera=%v", cam)
}
func measureFrames(t *testing.T, pic *Picture, size image.Point) {
	t.Helper()
	start := time.Now()
	last := pic.YUV()
	if last.Rect.Size() != size {
		t.Fatalf("wrong resolution %v", last.Rect)
	}
	n := 0
	for time.Since(start) < 3*time.Second {
		if img := pic.YUV(); img != last {
			last = img
			n++
		}
		time.Sleep(time.Millisecond)
	}
	t.Logf("%dp synthetic moving pattern: observed %d new decoded frames in 3 seconds", size.Y, n)
	if n < 10 {
		t.Fatal("video stalled")
	}
}
func TestShareAndCamera(t *testing.T) { testVideoCall(t, relaytest.Start(t), Smooth) }
func TestLiveVideo(t *testing.T)      { testVideoCall(t, liveEndpoint(t), FullHD) }

func TestLiveDetail(t *testing.T) { testVideoCall(t, liveEndpoint(t), HighDetail) }

func TestSoundBundle(t *testing.T) {
	var b soundBundle
	prior := bytes.Repeat([]byte{42}, 100)
	next := bytes.Repeat([]byte{213}, 140)
	if b.add(prior, 3, 1) != nil || b.add(next, 3, 2) != nil || b.add(next, 3, 2) != nil {
		t.Fatal("premature flush or stale audio from previous source")
	}
	packet := b.add(next, 3, 2)
	if bytes.Contains(packet, prior) || bytes.Count(packet, next) != 3 || !bytes.HasPrefix(packet, []byte(bundleHeader)) {
		t.Fatal("bad computer audio bundle")
	}
	if !bytes.Equal(b.add(next, 1, 2), next) {
		t.Fatal("two users should have no batching delay")
	}
}

func TestRevokeSound(t *testing.T) {
	r := &room{mixer: &mixer{}, soundSharing: true}
	r.sources[screen] = &publisher{sound: true}
	r.soundGeneration.Store(1)
	old := queuedMedia{soundGeneration: 1}
	if !old.current(r) {
		t.Fatal("current sound was blocked")
	}
	r.stopSound()
	if old.current(r) || r.sources[screen].sound {
		t.Fatal("stop retained queued or pending audio")
	}
	r.soundGeneration.Add(1)
	r.soundSharing = true
	if old.current(r) || !(queuedMedia{}).current(r) {
		t.Fatal("stale generation or voice misclassified")
	}
	r.soundSharing = false
	r.sources[screen].sound = true
	if err := r.changeAudio(Audio{Disabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := r.changeAudio(Audio{}); err != nil {
		t.Fatal(err)
	}
	if r.sources[screen].sound {
		t.Fatal("a pending share reacquired microphone menu consent")
	}
}

func TestComputerPlayoutLifetime(t *testing.T) {
	p := &peer{ctx: t.Context(), play: func(ctx context.Context, s *speaker) { <-ctx.Done() }}
	p.setComputer(true)
	first := p.computer.Load()
	p.setComputer(true)
	if first == nil || first != p.computer.Load() {
		t.Fatal("metadata update interrupted playback")
	}
	p.setComputer(false)
	if p.computer.Load() != nil || first.ctx.Err() == nil {
		t.Fatal("playback outlived sound sharing")
	}
	p.setComputer(true)
	if p.computer.Load() == first {
		t.Fatal("stale decoder reused")
	}
	p.setComputer(false)
}

// Match a 16:10 Wayland display. Only generated frames and microphone
// tones are used. Verify both voice directions while screen video is busy.
func TestLiveScreenAndSpeech(t *testing.T) {
	endpoint := liveEndpoint(t)
	if !vcodec.Available() {
		t.Skip("requires FFmpeg")
	}
	a := start(t, Config{Create: true, Server: endpoint, Name: "A", MicOn: true}, 450, 900, func(s *Session) {
		s.capture = func(ctx context.Context, _ capture.Source, fps int, emit func(*image.RGBA)) error {
			paintFrames(ctx, fps, image.Pt(3200, 2000), false, emit)
			return ctx.Err()
		}
		s.encode = func(ctx context.Context, o vcodec.Options, frames <-chan *image.RGBA, emit func([]byte)) error {
			o.Encoder = "libx264"
			return vcodec.Encode(ctx, o, frames, emit)
		}
	})
	defer a.stop(t)
	first := a.wait(t, func(s State) bool { return !s.Self.Muted })
	b := start(t, Config{Input: first.Invite.Code, Server: endpoint, Name: "B", MicOn: true}, 900, 450)
	defer b.stop(t)
	a.waitAudio(t)
	b.waitAudio(t)
	a.Share(capture.Source{}, HighDetail, false)
	received := b.wait(t, func(s State) bool { return len(s.Others) == 1 && s.Others[0].Screen != nil })
	pic := received.Others[0].Screen
	waitFrame(t, pic, false)
	last := pic.YUV()
	if last.Rect.Size() != image.Pt(2304, 1440) {
		t.Fatalf("unexpected desktop size %v", last.Rect)
	}
	const duration = 6 * time.Second
	aa, bb := a.heard.Load(), b.heard.Load()
	n := 0
	for start := time.Now(); time.Since(start) < duration; {
		if img := pic.YUV(); img != last {
			n++
			last = img
		}
		time.Sleep(2 * time.Millisecond)
	}
	heardA, heardB := a.heard.Load()-aa, b.heard.Load()-bb
	t.Logf("screen %v: %d new decoded frames over %v; matching 20 ms voice frames A=%d, B=%d (target %d each)", last.Rect.Size(), n, duration, heardA, heardB, duration/frameTime)
	if n < 30 || min(heardA, heardB) < int64(duration/frameTime)*9/10 {
		t.Fatal("interrupted media")
	}
}
