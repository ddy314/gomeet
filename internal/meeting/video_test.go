package meeting

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/color"
	"image/draw"
	"math"
	"os"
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

func computerTone(ctx context.Context, emit func([]float32)) error {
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

// Prefer the same software encoder on hosts with and without a GPU.
func softwareEncoder() string {
	if vcodec.Path() == "" {
		return "openh264"
	}
	return "libx264"
}

func TestPackagedCall(t *testing.T) {
	if os.Getenv("GOMEET_CHECK_INSTALL") != "1" {
		t.Skip("run beside native libraries")
	}
	t.Setenv("PATH", t.TempDir())
	t.Setenv("GOMEET_VIDEO_DECODER", "software")
	if vcodec.Path() != "" || !vcodec.Available() {
		t.Fatal("expected only in-process media")
	}
	t.Run("Tracks", TestShareAndCamera)
	t.Run("StopShare", TestStopShareKeepsSpeech)
	t.Run("Repair", TestLocalVideoRepair)
}

func testVideoCall(t *testing.T, server relay.Endpoint, quality Quality) {
	if !vcodec.Available() {
		t.Skip("requires video components")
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
			return computerTone(ctx, emit)
		}
		s.encode = func(ctx context.Context, o vcodec.Options, frames <-chan *image.RGBA, emit func([]byte)) error {
			o.Encoder = softwareEncoder()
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

func TestStopShareKeepsSpeech(t *testing.T) {
	testStopShareKeepsSpeech(t, relaytest.Start(t))
}

func TestLiveStopShare(t *testing.T) {
	testStopShareKeepsSpeech(t, liveEndpoint(t))
}

func testStopShareKeepsSpeech(t *testing.T, server relay.Endpoint) {
	if !vcodec.Available() {
		t.Skip("requires video components")
	}
	var stops atomic.Int32
	windowClosed := make(chan struct{})
	a := start(t, Config{Create: true, Server: server, Name: "A", MicOn: true}, 450, 900, func(s *Session) {
		s.capture = func(ctx context.Context, _ capture.Source, fps int, emit func(*image.RGBA)) error {
			ctx, cancel := context.WithCancel(ctx)
			defer cancel()
			go func() {
				select {
				case <-windowClosed:
					cancel()
				case <-ctx.Done():
				}
			}()
			paintFrames(ctx, fps, image.Pt(640, 360), false, emit)
			return nil
		}
		s.encode = func(ctx context.Context, o vcodec.Options, frames <-chan *image.RGBA, emit func([]byte)) error {
			o.Encoder = softwareEncoder()
			return vcodec.Encode(ctx, o, frames, emit)
		}
		s.writeMedia = func(conn *relay.Conn, m message) error {
			if bytes.HasPrefix(m.Packet, []byte(videoUpdate)) && m.Packet[12] == 0 && stops.Add(1) == 1 {
				return nil // the old relay drops media on queue overflow
			}
			return conn.Send(m)
		}
	})
	defer a.stop(t)
	first := a.wait(t, func(s State) bool { return !s.Self.Muted })
	b := start(t, Config{Server: server, Name: "B", Input: first.Invite.Code, MicOn: true}, 900, 450)
	defer b.stop(t)
	a.waitAudio(t)
	b.waitAudio(t)
	for _, stop := range []func(){a.StopShare, func() { close(windowClosed) }} {
		a.Share(capture.Source{}, Smooth, false)
		a.wait(t, func(s State) bool { return s.Self.Screen != nil && !s.Self.ScreenPending })
		st := b.wait(t, func(s State) bool { return len(s.Others) == 1 && s.Others[0].Screen != nil })
		waitFrame(t, st.Others[0].Screen, false)
		stop()
		for _, c := range []*client{a, b} {
			c.wait(t, func(s State) bool {
				return s.Invite.Code == first.Invite.Code && len(s.Others) == 1 && s.Others[0].Status == Connected &&
					s.Self.Screen == nil && s.Others[0].Screen == nil && !s.Self.Muted && !s.Others[0].Muted
			})
			c.waitAudio(t)
		}
	}
	if stops.Load() < 3 {
		t.Fatal("missing stop retry")
	}
}

func TestStopShareDiscardsVideoBacklog(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	share, stop := context.WithCancel(ctx)
	defer stop()
	r := &room{}
	p := &peer{}
	p.screenID.Store(123)
	r.video[screen].done.Store(share.Done())
	r.video[camera].done.Store(ctx.Done())
	started, release := make(chan struct{}), make(chan struct{})
	sent := make(chan []byte, 4)
	first := true
	r.vq.start(ctx, func(m message) error {
		if first {
			first = false
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return nil
			}
		}
		sent <- m.Packet
		return nil
	}, func() { t.Error("video queue closed the room") })
	write := r.packetWriter(ctx, "B", new(atomic.Uint32), false, p)
	frame := sampleSpeech(0)
	frame[1] = 128 | videoPT
	write(frame)
	<-started
	write(frame)
	frame[1] = videoPT
	write(frame) // incomplete screen packet must not leak into a camera bundle
	stop()
	frame[1] = 128 | videoPT
	binary.BigEndian.PutUint32(frame[8:], 456)
	write(frame)
	close(release)
	for _, want := range []uint32{123, 456} {
		select {
		case packet := <-sent:
			if id := binary.BigEndian.Uint32(packet[len(bundleHeader)+2+8:]); id != want {
				t.Fatalf("sent stale screen frame: SSRC %d, want %d", id, want)
			}
		case <-time.After(time.Second):
			t.Fatal("camera packet stalled")
		}
	}
}

func TestVideoUpdateOrder(t *testing.T) {
	r := &room{mixer: &mixer{}, notify: func(State) {}, media: make(chan queuedMedia, 4)}
	p := &peer{ctx: t.Context()}
	// The offerer may have sent an ordinary status while waiting for
	// the answer. Honor it until the first numbered update arrives.
	p.updates.enabled = true
	if err := r.negotiate(p, []byte(`{"video":{"camera":true}}`)); err != nil || p.video[camera].Load() == nil {
		t.Fatal("missed in-flight status while negotiating", err)
	}
	update := func(id uint64, flags byte) []byte {
		buf := make([]byte, reliableMinimum)
		copy(buf, videoUpdate)
		binary.BigEndian.PutUint64(buf[4:], id)
		buf[12] = flags
		return buf
	}
	r.receiveVideoUpdate(p, update(1, 2))
	screenPic := p.video[screen].Load()
	if screenPic == nil {
		t.Fatal("screen was not announced")
	}
	r.receiveVideoUpdate(p, update(2, 0))
	if screenPic.ctx.Err() == nil {
		t.Fatal("screen decoder survived stop")
	}
	r.receiveVideoUpdate(p, update(1, 2))
	if err := r.negotiate(p, []byte(`{"video":{"screen":true}}`)); err != nil {
		t.Fatal(err)
	}
	if p.video[screen].Load() != nil {
		t.Fatal("late update reopened a stopped screen")
	}
	p.updates.sent, p.updates.pending = 2, update(2, 0)
	r.receiveVideoUpdate(p, (<-r.media).Packet)
	if p.updates.pending == nil {
		t.Fatal("old acknowledgment canceled the stop retry")
	}
	r.receiveVideoUpdate(p, (<-r.media).Packet)
	if p.updates.pending != nil {
		t.Fatal("stop retry survived its acknowledgment")
	}
}

func TestLiveVideo(t *testing.T) { testVideoCall(t, liveEndpoint(t), FullHD) }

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
	if first == nil || !first.computerSound || first != p.computer.Load() {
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
		t.Skip("requires video components")
	}
	a := start(t, Config{Create: true, Server: endpoint, Name: "A", MicOn: true}, 450, 900, func(s *Session) {
		s.capture = func(ctx context.Context, _ capture.Source, fps int, emit func(*image.RGBA)) error {
			paintFrames(ctx, fps, image.Pt(3200, 2000), false, emit)
			return ctx.Err()
		}
		s.encode = func(ctx context.Context, o vcodec.Options, frames <-chan *image.RGBA, emit func([]byte)) error {
			o.Encoder = softwareEncoder()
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

func TestScreenStats(t *testing.T) {
	base := options(screen, HighDetail, 1, false)
	src := publisher{kind: screen, quality: HighDetail, opts: base}
	now := time.Now()
	if got := src.screenStats(now); got != (ScreenStats{MaxHeight: 1440, MaxFPS: 60}) {
		t.Fatal("incorrect initial ceiling", got)
	}
	src.frames.Add(48)
	src.bytes.Add(600000)
	if got := src.screenStats(now.Add(2 * time.Second)); got.FPS != 24 || got.Kbps != 2400 {
		t.Fatal("wrong measured output", got)
	}
	if got := src.screenStats(now.Add(3 * time.Second)); got.FPS != 0 || got.Kbps != 0 {
		t.Fatal("stale measurements on idle screen", got)
	}
	src.frames.Add(55)
	src.resize(MaxMembers-1, true, 3)
	src.screenStats(now.Add(3800 * time.Millisecond))
	src.blocked.Store(219)
	src.bytes.Store(60000)
	if got := src.screenStats(now.Add(4 * time.Second)); got != (ScreenStats{MaxHeight: 1440, MaxFPS: 60, FPS: 55, BlockMS: 219, Kbps: 480}) {
		t.Fatal("viewer change lost a measurement", got)
	}
}

func TestCaptureCadence(t *testing.T) {
	var clock captureClock
	start := time.Unix(100, 0)
	for i := range 120 {
		now := start.Add(time.Duration(i)*(time.Second/60) + time.Duration(i%2)*3*time.Millisecond)
		if !clock.accept(now, 60) {
			t.Fatalf("dropped frame %d after 3 ms jitter", i)
		}
	}
	start = start.Add(4 * time.Second)
	for i := range 60 {
		if got := clock.accept(start.Add(time.Duration(i)*(time.Second/60)), 30); got != (i%2 == 0) {
			t.Fatalf("frame %d after rate change, accepted=%t", i, got)
		}
	}
}

func TestVideoBacklogBudget(t *testing.T) {
	var q videoQueue
	q.start(t.Context(), func(message) error { return nil }, func() { t.Error("unexpected close") })
	now := time.Now()
	if n := q.backlog(now); n != 8 || cap(q.pending)-n < 4*(MaxMembers-1) {
		t.Fatal("insufficient space for concurrent camera and screen markers")
	}
	q.protect(now)
	if q.backlog(now) != 3 || q.backlog(now.Add(2*time.Second)) != 8 {
		t.Fatal("incorrect voice protection interval")
	}
	// A large IDR at a reduced bitrate must not trigger another
	// reduction just by waiting for the local byte pacer.
	q.bytes.SetLimit(325000)
	if got := q.backlog(now.Add(2 * time.Second)); got != 2 {
		t.Fatalf("byte pacing would make the queue too deep: %d", got)
	}
	q.bytes.SetLimit(160000)
	if q.backlog(now) != 1 {
		t.Fatal("minimum byte budget exceeded")
	}
	q.bytes.SetLimit(1000000)
	q.pace.SetLimit(30)
	if q.backlog(now) != 1 {
		t.Fatal("low bandwidth video queue stalled voice")
	}

	var b bundler
	var sent int
	for i := range 3 {
		b.add(make([]byte, videoMTU+42), i == 2, false, nil, func(packet []byte) {
			sent++
			if len(packet) > relay.MaxPacket {
				t.Fatal("bundle too large")
			}
		})
	}
	if sent != 1 {
		t.Fatal("three SRTP packets should fit one bundle")
	}
}

func TestScreenWriteStall(t *testing.T) {
	ctx := t.Context()
	var q videoQueue
	q.start(ctx, func(message) error { return nil }, func() { t.Error("unexpected close") })
	q.sharing.Store(true)
	packets, bandwidth := q.pace.Limit(), q.bytes.Limit()
	m := videoMessage{kind: screen, peer: ctx, message: message{Packet: make([]byte, 3900)}}
	if err := q.write(ctx, m, nil, func(message) error { time.Sleep(40 * time.Millisecond); return nil }); err != nil {
		t.Fatal(err)
	}
	until := time.UnixMilli(q.stalledUntil.Load())
	if until.Before(time.Now()) || q.backlog(until.Add(-time.Millisecond)) != 1 || q.backlog(until) != 8 {
		t.Fatal("stall did not bound and restore backlog")
	}
	if q.pace.Limit() != packets || q.bytes.Limit() != bandwidth {
		t.Fatal("rate limits changed")
	}
	q.sharing.Store(false)
	if q.backlog(until.Add(-time.Millisecond)) != 8 {
		t.Fatal("screen stall leaked to camera")
	}
}
