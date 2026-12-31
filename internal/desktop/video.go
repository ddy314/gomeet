package desktop

import (
	"context"
	"fmt"
	"image"
	"math"
	"runtime"
	"strconv"
	"time"

	"github.com/ddy314/gomeet/internal/capture"
	"github.com/ddy314/gomeet/internal/meeting"
	"github.com/ddy314/gomeet/internal/vcodec"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

var (
	videoIcon   = symbol(`<rect x="2.5" y="5" width="13" height="14" rx="3"/><path d="m15.5 10 6-3.5v11l-6-3.5z"/>`)
	videoOff    = symbol(`<path d="M3 3l18 18M6 6H5a2 2 0 0 0-2 2v8a2 2 0 0 0 2 2h9a2 2 0 0 0 2-2M10 6h4a2 2 0 0 1 2 2v3l5-3v8l-2-1"/>`)
	screenIcon  = symbol(`<rect x="2.5" y="3.5" width="19" height="14" rx="2.5"/><path d="M9 21h6m-3-3.5V21m0-7V7m-3 3 3-3 3 3"/>`)
	stopIcon    = symbol(`<rect x="5" y="5" width="14" height="14" rx="2" fill="currentColor" stroke="none"/>`)
	sidebarIcon = symbol(`<rect x="2.5" y="4" width="19" height="16" rx="2.5"/><path d="M15 4v16"/>`)
	largeIcon   = symbol(`<path d="M4 9V4h5m6 0h5v5m0 6v5h-5m-6 0H4v-5"/>`)
)

func (a *app) videoControls(open *ui.Signal[bool]) {
	cam := func() bool { return a.state.Get().Self.Camera != nil }
	sharing := func() bool { return a.state.Get().Self.Screen != nil }
	camLabel := func() string {
		if cam() {
			return "关闭视频"
		}
		return "开启视频"
	}
	shareLabel := func() string {
		if sharing() {
			return "停止共享"
		}
		return "共享屏幕"
	}
	style := callButton
	ui.Button("").Label(camLabel).Tooltip(camLabel).Style(style, s.When(cam, activeButton)).OnClick(func() {
		if a.session != nil {
			a.session.Camera(!cam())
		}
	}).Children(func() {
		ui.Show(cam, func() { icon(videoIcon, 23) }, func() { icon(videoOff, 23) })
	})
	ui.Button("").Label(shareLabel).Tooltip(shareLabel).Style(style, s.Background(secondaryContainer), s.TextColor(highlight), s.When(sharing, s.Background(dangerContainer), s.TextColor(danger), s.Hover(s.Background(s.Hex("#814442"))))).OnClick(func() {
		if sharing() {
			if a.session != nil {
				a.session.StopShare()
			}
			return
		}
		open.Set(true)
	}).Children(func() {
		ui.Show(sharing, func() { icon(stopIcon, 23) }, func() { icon(screenIcon, 23) })
	})
}

func (a *app) sharePanel(open *ui.Signal[bool], panel ui.Element) {
	selected := ui.NewSignal("0")
	sources := ui.NewSignal[*[]capture.Source](nil)
	warning := ui.NewSignal("")
	sound := ui.NewSignal(false)
	quality := ui.NewSignal(meeting.FullHD)
	ctx, cancel := context.WithCancel(context.Background())
	ui.OnCleanup(cancel)
	view := ui.Current()
	go func() {
		list, err := a.listSources(ctx)
		view.Post(func() {
			if ctx.Err() != nil {
				return
			}
			if err != nil || len(list) == 0 {
				warning.Set("找不到可共享的屏幕或窗口。")
				return
			}
			sources.Set(&list)
		})
	}()
	panel.Style(dialog, reveal, s.Width(520))
	ui.Row().Style(s.Gap(12)).Children(func() {
		ui.Icon(screenIcon).Style(s.Width(24), s.Height(24), s.TextColor(highlight))
		ui.Text("共享屏幕").Style(s.FontWeight(s.Medium), s.FontSize(24))
	})
	ui.Dynamic(func() {
		if msg := warning.Get(); msg != "" {
			ui.Text(msg).Style(s.TextColor(danger))
			return
		}
		choices := sources.Get()
		if choices == nil {
			ui.Text("正在获取可共享的内容…")
			return
		}
		ids := make([]string, len(*choices))
		for i := range ids {
			ids[i] = strconv.Itoa(i)
		}
		ui.Column().Style(s.Gap(8)).Children(func() {
			ui.Text("共享内容").Style(s.TextColor(light), s.FontSize(14))
			ui.SelectNamed(selected, ids, func(id string) string { i, _ := strconv.Atoi(id); return (*choices)[i].Name }).Label("共享内容").Style(s.Width(s.Fill), s.Height(44), s.Radius(8), s.BorderColor(outline))
			if runtime.GOOS == "linux" {
				ui.Text("开始共享后，在系统弹窗里选择屏幕或窗口。").Style(s.FontSize(13), s.TextColor(light))
			}
		})
	})
	ui.Column().Style(s.Gap(8)).Children(func() {
		ui.Row().Style(s.Gap(10), s.Align(s.Center)).Children(func() {
			ui.Text("画质").Style(s.TextColor(light), s.FontSize(14))
			ui.Text("以下为两人会议上限，精细模式优先保留文字清晰度").Style(s.FontSize(12), s.TextColor(light))
		})
		qualitySelector(quality)
	})
	ui.Row().Style(s.Gap(12), s.Background(tile), s.Padding(14), s.Radius(12)).Children(func() {
		ui.Column().Style(s.Grow(1), s.Gap(5)).Children(func() {
			ui.Text("共享电脑音频").Style(s.FontWeight(s.Semibold))
			hint := "仅共享其他应用的声音，不含会议和麦克风。"
			if a.audio.Peek().Disabled {
				hint = "电脑音频已停用。请先在麦克风菜单中启用。"
			}
			ui.Text(hint).Style(s.FontSize(13), s.TextColor(light))
		})
		if !a.audio.Peek().Disabled {
			toggleSwitch(sound, "共享电脑音频")
		}
	})
	ui.Row().Style(s.Justify(s.End), s.Gap(10), s.Margin(4, 0, 0, 0)).Children(func() {
		ui.Button("取消").Style(textAction).OnClick(func() { open.Set(false) })
		ui.Button("开始共享").Style(primary, s.Height(40)).Disabled(func() bool { return sources.Get() == nil }).OnClick(func() {
			list := sources.Peek()
			idx, err := strconv.Atoi(selected.Peek())
			if list == nil || err != nil || idx < 0 || idx >= len(*list) || a.session == nil {
				return
			}
			a.session.Share((*list)[idx], quality.Peek(), sound.Peek())
			open.Set(false)
		})
	})
}

func qualitySelector(value *ui.Signal[meeting.Quality]) {
	ui.RadioGroup(func() {
		for i, opt := range []struct {
			q             meeting.Quality
			title, detail string
		}{{meeting.Smooth, "流畅", "720p · 30 帧"}, {meeting.FullHD, "高清", "1080p · 60 帧"}, {meeting.HighDetail, "精细", "1440p · 60 帧"}} {
			if i > 0 {
				ui.Box().Style(s.Width(1), s.Background(outline))
			}
			active := func() bool { return value.Get() == opt.q }
			ui.RadioBase(value, opt.q).Label(opt.title+" "+opt.detail).Style(
				ghost, s.Align(s.Center), s.Grow(1), s.Width(0), s.Height(56), s.Radius(0), s.Padding(0), s.FontSize(14),
				s.When(i == 0, s.Radius(28, 0, 0, 28)), s.When(i == 2, s.Radius(0, 28, 28, 0)),
				s.When(active, s.Background(secondaryContainer), s.TextColor(onSecondaryContainer))).Children(func() {
				ui.Column().Style(s.Align(s.Center), s.Gap(2)).Children(func() {
					ui.Row().Style(s.Gap(4)).Children(func() {
						ui.Show(active, func() { icon(check, 16) })
						ui.Text(opt.title)
					})
					ui.Text(opt.detail).Style(s.FontSize(12), s.FontWeight(s.Regular))
				})
			})
		}
	}).Label("画质").Style(s.Direction(s.Horizontal), s.Gap(0), s.Height(58), s.Radius(29), s.BorderWidth(1), s.BorderColor(outline), s.Align(s.Stretch))
}

func screenQualityText(stats meeting.ScreenStats) string {
	if stats.MaxHeight == 0 {
		return ""
	}
	label := fmt.Sprintf("上限 %dp / %d 帧", stats.MaxHeight, stats.MaxFPS)
	if stats.Reduced {
		label = "已降档 · " + label
	}
	if stats.FPS > 0 {
		label += fmt.Sprintf("　编码 %d 帧/秒 · %.2f Mbps", stats.FPS, float64(stats.Kbps)/1000)
	}
	return label
}

func (a *app) sharingBar(pending, computerSound, disabled bool) {
	ui.Row().Style(s.Height(48), s.Background(mintContainer), s.TextColor(mint), s.Padding(0, 16), s.Radius(11), s.Gap(10), s.Margin(0, 0, 10, 0)).Children(func() {
		icon(screenIcon, 18)
		if pending {
			ui.Text("正在准备共享…").Style(s.TextColor(mint), s.FontWeight(s.Semibold))
			return
		}
		ui.Text("正在共享屏幕").Style(s.TextColor(mint), s.FontWeight(s.Semibold))
		ui.Text(func() string { return screenQualityText(a.state.Get().Self.ScreenStats) }).Style(s.FontSize(13), s.SingleLine(true), s.MinWidth(0))
		ui.Spacer()
		if disabled {
			ui.Text("电脑音频已停用").Style(s.FontSize(14))
			return
		}
		last := computerSound
		sound := ui.NewSignal(last)
		ui.Text("共享电脑音频").Style(s.FontSize(14))
		toggleSwitch(sound, "共享电脑音频")
		ui.Effect(func() {
			on := sound.Get()
			if on != last && a.session != nil {
				last = on
				a.session.ShareSound(on)
			}
		})
	})
}

func (a *app) members() []meeting.Participant {
	st := a.state.Get()
	return append([]meeting.Participant{st.Self}, st.Others...)
}

// Keep the camera players and their textures alive across speaking/mute events.
func (a *app) renderStage() {
	ui.DynamicOn(func() int {
		state := a.state.Get()
		if state.Self.Camera != nil {
			return len(state.Others) + 1
		}
		for _, other := range state.Others {
			if other.Camera != nil {
				return len(state.Others) + 1
			}
		}
		return 0
	}, func(n int) {
		if n == 0 {
			a.voiceStage()
			return
		}
		cols := min(2, n)
		if n > 4 {
			cols = 3
		}
		ui.Box().Style(s.Grow(1), s.MinHeight(0), s.Columns(s.Repeat(cols, s.Fr(1))), s.Rows(s.Repeat((n+cols-1)/cols, s.Fr(1))), s.Gap(12)).Children(func() {
			ui.ForStore(a.members, func(p meeting.Participant) string { return p.ID }, func(peer *ui.Store[meeting.Participant]) {
				id := ui.Untrack(func() string { return peer.Get().ID })
				index := 0
				for i, p := range a.state.Peek().Others {
					if p.ID == id {
						index = i + 1
						break
					}
				}
				participant(peer, index)
			})
		})
	})
}

// screenWindow is the native MyGo window. Tests use a stand-in so they can
// verify the enter/restore requests without creating a desktop window.
type screenWindow interface {
	SetFullScreen(bool)
	OnLeaveFullScreen(func()) func()
}

type screenView struct {
	video  *player
	focus  *ui.Signal[bool]
	toggle func()
}

func (a *app) sharedBy() meeting.Participant {
	for _, peer := range a.state.Get().Others {
		if peer.Screen != nil {
			return peer
		}
	}
	return meeting.Participant{}
}

// Keep one player for the lifetime of the incoming track. A speaking
// indicator, sidebar toggle or full-screen transition must not recreate it.
func (a *app) withScreen(room func(*screenView)) {
	ui.DynamicOn(func() *meeting.Picture { return a.sharedBy().Screen }, func(pic *meeting.Picture) {
		if pic == nil {
			room(nil)
			return
		}
		full := ui.NewSignal(false)
		screen := &screenView{video: newPlayer(pic), focus: ui.NewSignal(false)}
		screen.toggle = func() {
			on := !full.Peek()
			full.Set(on)
			if a.window != nil {
				a.window.SetFullScreen(on)
			}
		}
		if a.window != nil {
			off := a.window.OnLeaveFullScreen(func() { full.Set(false) })
			ui.OnCleanup(func() {
				off()
				if full.Peek() {
					a.window.SetFullScreen(false)
				}
			})
		}
		ui.Shortcut(0, ui.KeyF11, screen.toggle)
		ui.Shortcut(0, ui.KeyEscape, func() {
			if full.Peek() {
				screen.toggle()
			} else {
				screen.focus.Set(false)
			}
		})
		ui.Show(full, screen.fullscreen, func() { room(screen) })
	})
}

func (a *app) sharedStage(screen *screenView) {
	ui.Row().Style(s.Grow(1), s.MinHeight(0), s.Align(s.Stretch), s.Gap(12)).Children(func() {
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Background(s.Hex("#090f19")), s.Radius(14)).Children(func() {
			ui.Row().Style(s.Padding(0, 12), s.Gap(8), s.Height(44), s.NoShrink(true)).Children(func() {
				ui.Icon(screenIcon).Style(s.Width(17), s.Height(17), s.TextColor(mint))
				ui.Text(func() string { return a.sharedBy().Name + " 的屏幕" }).Style(s.Grow(1), s.SingleLine(true), s.MinWidth(0), s.FontWeight(s.Medium))
				ui.Text(func() string {
					// Sample both GPU surfaces and fallback images on the
					// existing UI clock without remounting the player.
					a.now.Get()
					w, h := screen.video.geometry()
					if w < 2 || h < 2 {
						return ""
					}
					return fmt.Sprintf("接收 %d × %d", w, h)
				}).Style(s.FontSize(13), s.TextColor(light), s.NoShrink(true))
				ui.Show(func() bool { return a.sharedBy().ComputerSound }, func() {
					ui.Text("电脑音频").Style(s.TextColor(mint), s.FontSize(13))
				})
				ui.Button("").Label("切换专注模式").Tooltip("显示或隐藏成员").Style(ghost, feedback, s.Width(32), s.Height(32), s.Padding(0), s.When(screen.focus, s.TextColor(mint), s.Background(raised))).OnClick(func() { screen.focus.Set(!screen.focus.Peek()) }).Children(func() { icon(sidebarIcon, 18) })
				action("全屏", largeIcon, s.Of(ghost, feedback, s.Height(32), s.Padding(0, 9), s.Gap(6), s.FontSize(14)), screen.toggle).Tooltip("双击画面或按 F11 全屏")
			})
			ui.Box().Style(s.Grow(1), s.MinHeight(0), s.MinWidth(0), s.Align(s.Center), s.Justify(s.Center)).OnPointer(func(e ui.PointerEvent) {
				if e.Kind == ui.PointerPress && e.Button == 0 && e.Clicks == 2 {
					screen.toggle()
				}
			}).Children(func() { screen.video.show(ui.Contain) })
		})
		ui.Show(func() bool { return !screen.focus.Get() }, a.cameraStrip)
	})
}

// Keep each camera mounted when a participant speaks or changes mute state.
func (a *app) cameraStrip() {
	ui.Column().Style(s.Width(174), s.Gap(9)).Children(func() {
		ui.ForStore(a.members, func(p meeting.Participant) string { return p.ID }, func(peer *ui.Store[meeting.Participant]) {
			speaking := func() bool { return peer.Get().Speaking }
			ui.Box().Style(s.Grow(1), s.MinHeight(0), s.MaxHeight(143), s.Background(tile), s.Radius(12), s.Align(s.Center), s.Justify(s.Center),
				s.BorderWidth(2), s.BorderColor(s.Transparent), s.When(speaking, s.BorderColor(mint))).Children(func() {
				ui.DynamicOn(func() *meeting.Picture { return peer.Get().Camera }, func(pic *meeting.Picture) {
					if pic != nil {
						newPlayer(pic).show(ui.Cover)
						return
					}
					ui.Row().Style(s.Gap(7), s.Padding(0, 10)).Children(func() {
						ui.Show(func() bool { return peer.Get().Muted }, func() { icon(micOff, 17) }, func() { icon(mic, 17) })
						ui.Text(func() string {
							p := peer.Get()
							if p.ID == a.state.Get().Self.ID {
								return p.Name + "（我）"
							}
							return p.Name
						}).Style(s.FontSize(14), s.SingleLine(true), s.MinWidth(0))
					})
				})
			})
		})
	})
}

type player struct {
	texture  *ui.Signal[*ui.VideoPlayer]
	geometry func() (int, int)
	bitmap   *ui.Bitmap
	waiting  *ui.Signal[string]
}

type videoSource interface {
	AcquireNV12() *vcodec.NV12
	YUV() *image.YCbCr
	Frame() *image.RGBA
	Failed() bool
}

func newPlayer(pic videoSource) *player {
	p := &player{bitmap: ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 1, 1))), waiting: ui.NewSignal("正在连接视频…")}
	p.geometry = p.bitmap.Size
	if src, ok := pic.(*meeting.Picture); ok {
		p.attachTexture(src)
	}
	var nv12 *vcodec.NV12
	var yuv *image.YCbCr
	var rgba *image.RGBA
	update := func() bool {
		// MyGo borrows the planes until the next UpdateYUV call.
		defer nv12.Release()
		if frame := pic.AcquireNV12(); frame != nil {
			if nv12 == frame {
				return false
			}
			nv12, yuv, rgba = frame, nil, nil
			p.bitmap.UpdateYUV(&ui.YUVImage{Format: ui.NV12, Width: frame.Width, Height: frame.Height, Matrix: ui.BT601,
				Planes: [3][]byte{frame.Y, frame.UV}, Strides: [3]int{frame.Width, frame.Width}})
		} else if img := pic.YUV(); img != nil {
			nv12 = nil
			if img == yuv {
				return false
			}
			yuv, rgba = img, nil
			p.bitmap.UpdateYUV(&ui.YUVImage{
				Format: ui.I420, Width: img.Rect.Dx(), Height: img.Rect.Dy(), Matrix: ui.BT601,
				Planes: [3][]byte{img.Y, img.Cb, img.Cr}, Strides: [3]int{img.YStride, img.CStride, img.CStride},
			})
		} else {
			img := pic.Frame()
			if img == nil || img == rgba {
				return false
			}
			nv12, yuv, rgba = nil, nil, img
			p.bitmap.Update(img)
		}
		p.waiting.Set("")
		return true
	}
	update()
	c := ui.Current()
	last := c.Now()
	var loop *ui.FrameLoop
	var wake func()
	loop = ui.OnFrame(func(f ui.Frame) bool {
		if pic.Failed() && (p.texture == nil || p.texture.Peek() == nil) {
			p.waiting.Set("无法解码，请检查视频组件")
			return false
		}
		if update() {
			last = f.Now
		}
		if f.Now.Sub(last) > 100*time.Millisecond {
			// Don't keep a high-refresh display awake for a stalled stream.
			wake = c.After(50*time.Millisecond, loop.Start)
			return false
		}
		return true
	})
	ui.OnCleanup(func() {
		nv12.Release()
		nv12 = nil
		if wake != nil {
			wake()
		}
	})
	return p
}

func (p *player) show(fit ui.Fit) {
	style := s.Of(s.Position(s.Absolute), s.Left(0), s.Top(0), s.Width(s.Fill), s.Height(s.Fill))
	fallback := func() {
		ui.Image(p.bitmap).Fit(fit).Style(style)
		ui.Show(func() bool { return p.waiting.Get() != "" }, func() {
			ui.Text(p.waiting).Style(s.FontSize(13), s.TextColor(light), s.TextAlign(s.Center))
		})
	}
	if p.texture == nil {
		fallback()
		return
	}
	ui.DynamicOn(p.texture.Get, func(v *ui.VideoPlayer) {
		if v == nil {
			fallback()
			return
		}
		ui.Video(v).Fit(fit).Style(style)
	})

}

// Keep the fullscreen surface free of overlays, even when the pointer moves.
func (screen *screenView) fullscreen() {
	zoom := ui.NewSignal(float32(1))
	x, y := ui.NewSignal(float32(0)), ui.NewSignal(float32(0))
	canvas := ui.Box().Style(page, s.Overflow(s.Clip), s.Background(s.Hex("#05070a")), s.TextColor(white),
		s.When(func() bool { return zoom.Get() > 1 }, s.Cursor(s.CursorGrab)))

	// Limit panning to the actual picture, excluding the letterbox bars.
	pan := func(bounds ui.Rect, dx, dy float32) {
		w, h := screen.video.geometry()
		scale := min(bounds.W/float32(w), bounds.H/float32(h)) * zoom.Peek()
		maxX := max(0, (float32(w)*scale-bounds.W)/2)
		maxY := max(0, (float32(h)*scale-bounds.H)/2)
		x.Set(min(maxX, max(-maxX, dx)))
		y.Set(min(maxY, max(-maxY, dy)))
	}
	// The pose scales around the viewport center. Compensate for the
	// distance to the pointer so the same image point stays underneath.
	zoomAt := func(value, px, py float32) {
		b := canvas.Bounds()
		// Round off tiny residuals after opposite wheel movements.
		if value <= 1.00001 {
			zoom.Set(1)
			x.Set(0)
			y.Set(0)
			return
		}
		next := min(3, value)
		ratio := next / zoom.Peek()
		zoom.Set(next)
		px -= b.W / 2
		py -= b.H / 2
		pan(b, px+(x.Peek()-px)*ratio, py+(y.Peek()-py)*ratio)
	}
	center := func(value float32) {
		b := canvas.Bounds()
		zoomAt(value, b.W/2, b.H/2)
	}
	ui.Shortcut(ui.Cmd, ui.KeyEqual, func() { center(zoom.Peek() + .5) })
	ui.Shortcut(ui.Cmd, ui.KeyMinus, func() { center(zoom.Peek() - .5) })
	ui.Shortcut(ui.Cmd, ui.Key0, func() { center(1) })

	var lastX, lastY float32
	canvas.OnScroll(func(e ui.ScrollEvent) bool {
		// Wheel notches and fractional touchpad deltas are both in DIPs.
		// Use a multiplicative scale, and stop when the fingers lift.
		if e.DY != 0 && !e.Momentum {
			zoomAt(zoom.Peek()*float32(math.Exp2(-float64(e.DY)/400)), e.X, e.Y)
		}
		return true
	}).OnPinch(func(e ui.Pinch) {
		zoomAt(zoom.Peek()*e.Scale, e.X, e.Y)
	}).OnPointer(func(e ui.PointerEvent) {
		if e.Button != 0 {
			return
		}
		switch e.Kind {
		case ui.PointerPress:
			if e.Clicks == 2 {
				screen.toggle()
				return
			}
			lastX, lastY = e.X, e.Y
		case ui.PointerMove:
			if zoom.Peek() > 1 {
				pan(canvas.Bounds(), x.Peek()+e.X-lastX, y.Peek()+e.Y-lastY)
			}
			lastX, lastY = e.X, e.Y
		}
	}).Children(func() {
		ui.Box().Style(page, s.Align(s.Center), s.Justify(s.Center), s.Scale(zoom), s.X(x), s.Y(y)).Children(func() { screen.video.show(ui.Contain) })
	})
}
