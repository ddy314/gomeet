package desktop

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/draw"
	"testing"
	"time"

	"github.com/ddy314/gomeet/internal/capture"
	"github.com/ddy314/gomeet/internal/meeting"
	"github.com/ddy314/gomeet/internal/vcodec"
	"github.com/egoist/mygo/ui"
)

func TestShareUI(t *testing.T) {
	a := newApp(preferences{Name: "小夏"}, "")
	a.listSources = func(context.Context) ([]capture.Source, error) {
		return []capture.Source{{Name: "整个屏幕"}, {Name: "单个窗口", Window: true}}, nil
	}
	state := meeting.State{Self: meeting.Participant{Member: meeting.Member{Name: "小夏", ID: "a", Muted: true}}, Invite: meeting.Invite{Code: "123456789"}, Others: []meeting.Participant{{Member: meeting.Member{Name: "林溪", ID: "b"}, Status: meeting.Connected}}}
	a.state.Set(&state)
	a.inCall.Set(true)
	a.started = time.Now()
	a.now.Set(a.started)
	tt := ui.NewTester(a.view, 800, 560)
	tt.Advance(time.Second)
	shot(t, tt, "compact-call")
	click(t, tt, "共享屏幕")
	waitText(t, tt, "整个屏幕")
	shot(t, tt, "share")
	const normal, detail = "高清 1080p · 60 帧", "精细 1440p · 60 帧"
	if !tt.Checked(normal) {
		t.Fatal("expected 1080p default")
	}
	click(t, tt, detail)
	if !tt.Checked(detail) || tt.Checked(normal) {
		t.Fatal("quality selection did not move")
	}
	tt.Key(0, ui.KeyLeft)
	if !tt.Checked(normal) {
		t.Fatal("keyboard quality change failed")
	}
	click(t, tt, "共享电脑音频")
	shot(t, tt, "sound-on")
	click(t, tt, "取消")
	if tt.HasText("开始共享") {
		t.Fatal("dialog did not close")
	}
	sharing := state
	sharing.Self.Screen = &meeting.Picture{}
	sharing.Self.ScreenStats = meeting.ScreenStats{MaxHeight: 1440, MaxFPS: 30, Reduced: true, FPS: 28, Kbps: 2410}
	sharing.Self.ComputerSound = true
	a.state.Set(&sharing)
	tt.Frame()
	tt.Advance(time.Second)
	shot(t, tt, "sending")
	if !tt.HasText("停止共享") || !tt.HasText("共享电脑音频") || !tt.HasText("已降帧 · 上限 1440p / 30 帧　编码 28 帧/秒 · 2.41 Mbps") {
		t.Fatal(tt.Texts())
	}
	recovered := sharing
	recovered.Self.ScreenStats = meeting.ScreenStats{MaxHeight: 1440, MaxFPS: 60}
	a.state.Set(&recovered)
	tt.Frame()
	if !tt.HasText("上限 1440p / 60 帧") {
		t.Fatal("stale quality after recovery", tt.Texts())
	}
	a.session = meeting.New()
	click(t, tt, "停止共享")
	a.state.Set(&state)
	tt.Frame()
	if !a.inCall.Peek() || a.session == nil || !tt.HasText("共享屏幕") || !tt.HasText("林溪") || tt.HasText("共享电脑音频") {
		t.Fatal("stop sharing left the voice room", tt.Texts())
	}
	receiving := state
	receiving.Others = append([]meeting.Participant(nil), state.Others...)
	img := image.NewRGBA(image.Rect(0, 0, 1280, 720))
	draw.Draw(img, img.Rect, image.NewUniform(color.RGBA{30, 115, 210, 255}), image.Point{}, draw.Src)
	receiving.Others[0].Screen = meeting.NewPicture(img)
	receiving.Others[0].ComputerSound = true
	a.state.Set(&receiving)
	tt.Frame()
	tt.Advance(time.Second)
	shot(t, tt, "receiving")
	if !tt.HasText("接收 1280 × 720") {
		t.Fatal("expected decoded size, independent of window size", tt.Texts())
	}
	_, _, blue, _ := tt.Image().At(300, 272).RGBA()
	if blue < 180*257 {
		t.Fatal("the shared image is not visible")
	}
	click(t, tt, "切换专注模式")
	if !tt.HasText("林溪 的屏幕") {
		t.Fatal(tt.Texts())
	}
}

type testWindow struct {
	full bool
	left func()
}

func (w *testWindow) SetFullScreen(full bool) {
	w.full = full
	if !full && w.left != nil {
		w.left()
	}
}
func (w *testWindow) OnLeaveFullScreen(fn func()) func() {
	w.left = fn
	return func() { w.left = nil }
}

func TestScreenFullscreen(t *testing.T) {
	a := newApp(preferences{Name: "小夏"}, "")
	win := &testWindow{}
	a.window = win
	img := image.NewRGBA(image.Rect(0, 0, 1280, 720))
	fill := func(r image.Rectangle, c color.RGBA) { draw.Draw(img, r, image.NewUniform(c), image.Point{}, draw.Src) }
	fill(img.Rect, color.RGBA{30, 115, 210, 255})
	fill(image.Rect(0, 0, 40, 720), color.RGBA{200, 20, 10, 255})
	fill(image.Rect(1240, 0, 1280, 720), color.RGBA{0, 220, 90, 255})
	// An off-center marker lets us distinguish pointer-anchored zoom
	// from magnification around the viewport's center.
	fill(image.Rect(315, 175, 325, 185), color.RGBA{255, 255, 255, 255})
	who := meeting.Participant{Member: meeting.Member{Name: "林溪", ID: "b"}, Status: meeting.Connected, Screen: meeting.NewPicture(img)}
	state := meeting.State{Self: meeting.Participant{Member: meeting.Member{Name: "小夏", ID: "a"}}, Invite: meeting.Invite{Code: "123456789"}, Others: []meeting.Participant{who}}
	a.state.Set(&state)
	a.inCall.Set(true)
	a.started = time.Now()
	a.now.Set(a.started)
	tt := ui.NewTester(a.view, 800, 560)
	tt.Advance(time.Second)
	check := func(full bool) {
		t.Helper()
		if win.full != full || tt.HasText("离开会议") == full || tt.HasText("林溪 的屏幕") == full {
			t.Fatalf("wanted full=%v, got native=%v, view=%q", full, win.full, tt.Texts())
		}
	}
	click(t, tt, "全屏")
	check(true)
	tt.Resize(1280, 720)
	tt.Frame()
	unobstructed := func() {
		t.Helper()
		if len(tt.Texts()) != 0 || !bytes.Equal(tt.Image().Pix, img.Pix) {
			t.Fatalf("fullscreen changed or obstructed the shared image: %v", tt.Texts())
		}
	}
	unobstructed()
	tt.MoveTo(ui.Point{X: 640, Y: 675})
	tt.Frame()
	unobstructed()
	shot(t, tt, "fullscreen-hover")
	// Changing speaker activity must keep both the player and fullscreen.
	speaking := state
	speaking.Others = []meeting.Participant{who}
	speaking.Others[0].Speaking = true
	a.state.Set(&speaking)
	tt.Frame()
	check(true)
	tt.Advance(3 * time.Second)
	unobstructed()
	shot(t, tt, "fullscreen")
	anchor := ui.Point{X: 320, Y: 180}
	markerWidth := func() int {
		t.Helper()
		view := tt.Image()
		if view.RGBAAt(320, 180).G < 245 {
			t.Fatal("zoom moved the image under the pointer")
		}
		width := 0
		for x := 0; x < 1280; x++ {
			if view.RGBAAt(x, 180).G > 245 {
				width++
			}
		}
		return width
	}
	tt.MoveTo(anchor)
	tt.Wheel(anchor, 0, -100, false, 0)
	if r, _, _, _ := tt.Image().At(5, 180).RGBA(); r >= 170*257 {
		t.Fatal("wheel did not zoom in")
	}
	for range 3 {
		tt.Wheel(anchor, 0, -100, false, 0)
	}
	if w := markerWidth(); w < 18 || w > 21 {
		t.Fatalf("wheel zoom width %d", w)
	}
	shot(t, tt, "fullscreen-zoom")
	for range 4 {
		tt.Wheel(anchor, 0, 100, false, 0)
	}
	unobstructed()
	for range 10 {
		tt.SendScroll(anchor, ui.ScrollEvent{DY: -20, Precise: true, Phase: ui.ScrollMoved})
	}
	if w := markerWidth(); w < 12 || w > 15 {
		t.Fatalf("touchpad zoom width %d", w)
	}
	tt.SendScroll(anchor, ui.ScrollEvent{DY: 500, Precise: true, Momentum: true})
	if markerWidth() <= 10 {
		t.Fatal("momentum changed zoom")
	}
	tt.Pinch(anchor, 4)
	if w := markerWidth(); w < 27 || w > 31 {
		t.Fatalf("pinch did not respect zoom limit: %d", w)
	}
	tt.Pinch(anchor, .25)
	unobstructed()
	tt.Key(ui.Cmd, ui.KeyEqual)
	if r, _, _, _ := tt.Image().At(5, 300).RGBA(); r >= 170*257 {
		t.Fatal("keyboard did not zoom in")
	}
	tt.Drag(ui.Point{X: 300, Y: 300}, ui.Point{X: 800, Y: 300})
	if r, _, _, _ := tt.Image().At(5, 300).RGBA(); r < 170*257 {
		t.Fatal("drag did not reveal left edge")
	}
	tt.Key(ui.Cmd, ui.Key0)
	unobstructed()
	tt.Key(ui.Cmd, ui.KeyEqual)
	tt.Key(ui.Cmd, ui.KeyMinus)
	unobstructed()
	tt.Key(0, ui.KeyEscape)
	check(false)
	tt.Resize(800, 560)
	tt.ClickCount(ui.Point{X: 220, Y: 260}, 1)
	tt.ClickCount(ui.Point{X: 220, Y: 260}, 2)
	check(true)
	tt.ClickCount(ui.Point{X: 350, Y: 180}, 1)
	tt.ClickCount(ui.Point{X: 350, Y: 180}, 2)
	check(false)
	tt.Key(0, ui.KeyF11)
	check(true)
	tt.Key(0, ui.KeyF11)
	check(false)
	tt.Key(0, ui.KeyF11)
	win.SetFullScreen(false)
	tt.Frame()
	check(false)
	tt.Key(0, ui.KeyF11)
	check(true)
	ended := state
	ended.Others = []meeting.Participant{who}
	ended.Others[0].Screen = nil
	a.state.Set(&ended)
	tt.Frame()
	if win.full || win.left != nil || !tt.HasText("林溪") || !tt.HasText("静音") || tt.HasText("林溪 的屏幕") {
		t.Fatal("screen ended without restoring window", tt.Texts())
	}
	a.state.Set(&state)
	tt.Frame()
	tt.Key(0, ui.KeyF11)
	check(true)
	alone := state
	alone.Others = nil
	a.state.Set(&alone)
	tt.Frame()
	if win.full || win.left != nil || !tt.HasText("等待朋友加入") {
		t.Fatal("peer left without restoring window", tt.Texts())
	}
	a.state.Set(&state)
	tt.Frame()
	tt.Key(0, ui.KeyF11)
	check(true)
	a.leave()
	tt.Frame()
	if win.full || win.left != nil || !tt.HasText("加入会议") {
		t.Fatal("leaving did not restore window", tt.Texts())
	}
}

type testVideo struct{ yuv *image.YCbCr }

func (*testVideo) AcquireNV12() *vcodec.NV12 { return nil }
func (p *testVideo) YUV() *image.YCbCr       { return p.yuv }
func (*testVideo) Frame() *image.RGBA        { panic("unexpected RGBA fallback") }
func (*testVideo) Failed() bool              { return false }

func TestPlayerYUV(t *testing.T) {
	solid := func(luma byte) *image.YCbCr {
		im := image.NewYCbCr(image.Rect(0, 0, 320, 180), image.YCbCrSubsampleRatio420)
		for i := range im.Y {
			im.Y[i] = luma
		}
		for i := range im.Cb {
			im.Cb[i] = 128
			im.Cr[i] = 128
		}
		return im
	}
	src := &testVideo{solid(235)}
	tt := ui.NewTester(func() { newPlayer(src).show(ui.Contain) }, 320, 180)
	tt.Advance(time.Second)
	if r, _, _, _ := tt.Image().At(160, 90).RGBA(); r < 245*257 {
		t.Fatal("initial YUV was not displayed")
	}
	src.yuv = solid(16)
	tt.Advance(100 * time.Millisecond)
	if r, _, _, _ := tt.Image().At(160, 90).RGBA(); r > 10*257 {
		t.Fatal("updated YUV was not displayed")
	}
}

type testNV12 struct{ frame *vcodec.NV12 }

func (p *testNV12) AcquireNV12() *vcodec.NV12 { return p.frame }
func (*testNV12) YUV() *image.YCbCr           { panic("unexpected planar conversion") }
func (*testNV12) Frame() *image.RGBA          { panic("unexpected RGBA conversion") }
func (*testNV12) Failed() bool                { return false }

func TestPlayerNV12(t *testing.T) {
	solid := func(luma byte) *vcodec.NV12 {
		return &vcodec.NV12{Width: 320, Height: 180, Y: bytes.Repeat([]byte{luma}, 320*180), UV: bytes.Repeat([]byte{128}, 320*90)}
	}
	src := &testNV12{solid(235)}
	tt := ui.NewTester(func() { newPlayer(src).show(ui.Contain) }, 320, 180)
	tt.Advance(time.Second)
	if r, _, _, _ := tt.Image().At(160, 90).RGBA(); r < 245*257 {
		t.Fatal("missing initial NV12 frame")
	}
	src.frame = solid(16)
	tt.Advance(100 * time.Millisecond)
	if r, _, _, _ := tt.Image().At(160, 90).RGBA(); r > 10*257 {
		t.Fatal("missing updated NV12 frame")
	}
}

// BenchmarkBitmapUpdateYUV measures only the CPU work of handing a frame
// to MyGo. The renderer uploads the planes later.
func BenchmarkBitmapUpdateYUV(b *testing.B) {
	for _, format := range []ui.YUVFormat{ui.NV12, ui.I420} {
		name := "NV12"
		if format == ui.I420 {
			name = "I420"
		}
		b.Run(name, func(b *testing.B) {
			const w, h = 2560, 1440
			img := ui.YUVImage{Format: format, Width: w, Height: h, Planes: [3][]byte{make([]byte, w*h), make([]byte, w*h/2), make([]byte, w*h/4)}, Strides: [3]int{w, w, w / 2}}
			if format == ui.I420 {
				img.Strides[1] = w / 2
			}
			bitmap := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 1, 1)))
			for b.Loop() {
				bitmap.UpdateYUV(&img)
			}
		})
	}
}

func TestVoiceStageMotion(t *testing.T) {
	a := newApp(preferences{Name: "小夏"}, "")
	state := meeting.State{Invite: meeting.Invite{Code: "123456789"}, Self: meeting.Participant{Member: meeting.Member{Name: "小夏", ID: "a", Muted: true}}}
	for _, name := range []string{"林溪", "言舟", "晓岚", "子墨", "阿澄"} {
		state.Others = append(state.Others, meeting.Participant{Member: meeting.Member{ID: name, Name: name}, Status: meeting.Connected})
	}
	state.Others[0].Speaking = true
	a.state.Set(&state)
	a.inCall.Set(true)
	a.started = time.Now()
	a.now.Set(a.started.Add(84 * time.Second))
	tt := ui.NewTester(a.view, 800, 560)
	tt.Advance(time.Second)
	if !tt.HasText("林溪 正在说话") {
		t.Fatal(tt.Texts())
	}
	shot(t, tt, "group")
	for _, label := range []string{"打开麦克风", "选择音频设备", "开启视频", "共享屏幕", "音量", "离开会议"} {
		r, ok := tt.Find(label)
		if !ok || r.W < 44 || r.H < 44 || r.W > 74 {
			t.Fatalf("missing or oversized control %s %+v", label, r)
		}
	}
	r, _ := tt.Find("共享屏幕")
	sample := func() color.Color { return tt.Image().At(int(r.X+9), int(r.Y+r.H/2)) }
	before := sample()
	if err := tt.Hover("共享屏幕"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.Advance(50 * time.Millisecond)
	during := sample()
	tt.Advance(150 * time.Millisecond)
	after := sample()
	if before == after || during == before || during == after {
		t.Fatalf("no intermediate hover color: %v %v %v", before, during, after)
	}
	shot(t, tt, "group-hover")
	tt.PressButton(ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2}, 0, 1)
	tt.Advance(180 * time.Millisecond)
	if sample() == after {
		t.Fatal("missing pressed state")
	}
	shot(t, tt, "group-down")
}
