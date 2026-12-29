package desktop

import (
	"context"
	"image"
	"runtime"
	"strconv"
	"time"

	"github.com/ddy314/gomeet/internal/capture"
	"github.com/ddy314/gomeet/internal/meeting"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

var (
	videoIcon    = symbol(`<rect x="2.5" y="5" width="13" height="14" rx="3"/><path d="m15.5 10 6-3.5v11l-6-3.5z"/>`)
	videoOff     = symbol(`<path d="M3 3l18 18M6 6H5a2 2 0 0 0-2 2v8a2 2 0 0 0 2 2h9a2 2 0 0 0 2-2M10 6h4a2 2 0 0 1 2 2v3l5-3v8l-2-1"/>`)
	screenIcon   = symbol(`<rect x="2.5" y="3.5" width="19" height="14" rx="2.5"/><path d="M9 21h6m-3-3.5V21m0-7V7m-3 3 3-3 3 3"/>`)
	stopIcon     = symbol(`<rect x="5" y="5" width="14" height="14" rx="2" fill="currentColor" stroke="none"/>`)
	sidebarIcon  = symbol(`<rect x="2.5" y="4" width="19" height="16" rx="2.5"/><path d="M15 4v16"/>`)
	exitFullIcon = symbol(`<path d="M4 9h5V4m6 0v5h5m0 6h-5v5m-6 0v-5H4"/>`)
	largeIcon    = symbol(`<path d="M4 9V4h5m6 0h5v5m0 6v5h-5m-6 0H4v-5"/>`)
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
	style := s.Of(control, s.Width(128), s.Padding(0, 10))
	ui.Button("").Label(camLabel).Style(style, s.When(cam, s.Background(s.Hex("#1e4848")), s.TextColor(mint))).OnClick(func() {
		if a.session != nil {
			a.session.Camera(!cam())
		}
	}).Children(func() {
		ui.Show(cam, func() { icon(videoIcon, 19) }, func() { icon(videoOff, 19) })
		ui.Text(camLabel)
	})
	ui.Button("").Label(shareLabel).Style(style, s.TextColor(mint), s.When(sharing, s.Background(s.Hex("#56313e")), s.TextColor(s.Hex("#ffb0b8")))).OnClick(func() {
		if sharing() {
			if a.session != nil {
				a.session.StopShare()
			}
			return
		}
		open.Set(true)
	}).Children(func() {
		ui.Show(sharing, func() { icon(stopIcon, 19) }, func() { icon(screenIcon, 19) })
		ui.Text(shareLabel)
	})
}

func (a *app) sharePanel(open *ui.Signal[bool], panel ui.Element) {
	selected := ui.NewSignal("0")
	sources := ui.NewSignal[*[]capture.Source](nil)
	warning := ui.NewSignal("")
	sound := ui.NewSignal(false)
	quality := ui.NewSignal("高清 · 1080p 60 帧")
	qualities := []string{quality.Peek(), "流畅 · 720p 30 帧", "精细 · 1440p 60 帧"}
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
	panel.Style(s.Width(510), s.Background(surface), s.Radius(19), s.Padding(26), s.Gap(14))
	ui.Row().Style(s.Gap(12)).Children(func() {
		ui.Icon(screenIcon).Style(s.Width(24), s.Height(24), s.TextColor(mint))
		ui.Text("共享屏幕").Style(s.FontWeight(s.Bold), s.FontSize(21))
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
			ui.Text("共享内容").Style(s.FontWeight(s.Semibold))
			ui.SelectNamed(selected, ids, func(id string) string { i, _ := strconv.Atoi(id); return (*choices)[i].Name }).Label("共享内容").Style(s.Width(s.Fill), s.Height(40))
			if runtime.GOOS == "linux" {
				ui.Text("下一步在系统窗口中选择具体的屏幕或窗口。").Style(s.FontSize(13), s.TextColor(light))
			}
		})
	})
	ui.Column().Style(s.Gap(8)).Children(func() {
		ui.Text("画质").Style(s.FontWeight(s.Semibold))
		ui.SelectNamed(quality, qualities, func(s string) string { return s }).Label("画质").Style(s.Width(s.Fill), s.Height(40))
	})
	ui.Row().Style(s.Gap(12), s.Background(tile), s.Padding(14), s.Radius(12)).Children(func() {
		ui.Column().Style(s.Grow(1), s.Gap(5)).Children(func() {
			ui.Text("共享电脑音频").Style(s.FontWeight(s.Semibold))
			hint := "包括其他窗口的播放声。排除本次会议，麦克风单独控制。"
			if a.audio.Peek().Disabled {
				hint = "电脑音频已停用。请先在麦克风菜单中启用。"
			}
			ui.Text(hint).Style(s.FontSize(13), s.TextColor(light))
		})
		if !a.audio.Peek().Disabled {
			ui.Switch(sound, "").Label("共享电脑音频")
		}
	})
	ui.Row().Style(s.Justify(s.End), s.Gap(10), s.Margin(4, 0, 0, 0)).Children(func() {
		ui.Button("取消").Style(ghost, s.Height(42)).OnClick(func() { open.Set(false) })
		ui.Button("开始共享").Style(primary, s.Height(42)).OnClick(func() {
			list := sources.Peek()
			idx, err := strconv.Atoi(selected.Peek())
			if list == nil || err != nil || idx < 0 || idx >= len(*list) || a.session == nil {
				return
			}
			for i, q := range qualities {
				if q == quality.Peek() {
					a.session.Share((*list)[idx], meeting.Quality(i), sound.Peek())
					open.Set(false)
					return
				}
			}
		})
	})
}

func (a *app) sharingBar(self meeting.Participant) {
	ui.Row().Style(s.Height(42), s.Background(s.Hex("#183c3b")), s.Padding(0, 16), s.Radius(11), s.Gap(10), s.Margin(0, 0, 10, 0)).Children(func() {
		icon(screenIcon, 18)
		if self.ScreenPending {
			ui.Text("正在准备共享…").Style(s.TextColor(mint), s.FontWeight(s.Semibold))
			return
		}
		ui.Text("正在共享屏幕").Style(s.TextColor(mint), s.FontWeight(s.Semibold))
		ui.Spacer()
		if a.audio.Get().Disabled {
			ui.Text("电脑音频已停用").Style(s.FontSize(14))
			return
		}
		last := self.ComputerSound
		sound := ui.NewSignal(last)
		ui.Text("共享电脑音频").Style(s.FontSize(14))
		ui.Switch(sound, "").Label("共享电脑音频")
		ui.Effect(func() {
			on := sound.Get()
			if on != last && a.session != nil {
				last = on
				a.session.ShareSound(on)
			}
		})
	})
}

func renderStage(state *meeting.State) {
	if len(state.Others) == 0 && state.Self.Camera == nil {
		waiting(state)
		return
	}
	n := len(state.Others) + 1
	cols := min(2, n)
	if n > 4 {
		cols = 3
	}
	ui.Box().Style(s.Grow(1), s.MinHeight(0), s.Columns(s.Repeat(cols, s.Fr(1))), s.Rows(s.Repeat((n+cols-1)/cols, s.Fr(1))), s.Gap(12)).Children(func() {
		participant(state.Self, 0)
		for i, p := range state.Others {
			participant(p, i+1)
		}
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
				ui.Show(func() bool { return a.sharedBy().ComputerSound }, func() {
					ui.Text("电脑音频").Style(s.TextColor(mint), s.FontSize(13))
				})
				ui.Button("").Label("切换专注模式").Tooltip("显示或隐藏成员").Style(ghost, s.Width(32), s.Height(32), s.Padding(0), s.When(screen.focus, s.TextColor(mint), s.Background(raised))).OnClick(func() { screen.focus.Set(!screen.focus.Peek()) }).Children(func() { icon(sidebarIcon, 18) })
				action("全屏", largeIcon, s.Of(ghost, s.Height(32), s.Padding(0, 9), s.Gap(6), s.FontSize(14)), screen.toggle).Tooltip("双击画面或按 F11 全屏")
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
	members := func() []meeting.Participant {
		st := a.state.Get()
		return append([]meeting.Participant{st.Self}, st.Others...)
	}
	ui.Column().Style(s.Width(174), s.Gap(9)).Children(func() {
		ui.ForStore(members, func(p meeting.Participant) string { return p.ID }, func(peer *ui.Store[meeting.Participant]) {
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
	bitmap  *ui.Bitmap
	waiting *ui.Signal[string]
}

type videoSource interface {
	YUV() *image.YCbCr
	Frame() *image.RGBA
	Failed() bool
}

func newPlayer(pic videoSource) *player {
	p := &player{bitmap: ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 1, 1))), waiting: ui.NewSignal("正在连接视频…")}
	var yuv *image.YCbCr
	var rgba *image.RGBA
	update := func() bool {
		if img := pic.YUV(); img != nil {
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
			yuv, rgba = nil, img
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
		if pic.Failed() {
			p.waiting.Set("无法解码，请检查 FFmpeg")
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
		if wake != nil {
			wake()
		}
	})
	return p
}

func (p *player) show(fit ui.Fit) {
	ui.Image(p.bitmap).Fit(fit).Style(s.Position(s.Absolute), s.Left(0), s.Top(0), s.Width(s.Fill), s.Height(s.Fill))
	ui.Show(func() bool { return p.waiting.Get() != "" }, func() {
		ui.Text(p.waiting).Style(s.FontSize(13), s.TextColor(light), s.TextAlign(s.Center))
	})
}

// fullscreen reserves the whole content surface for the share. The toolbar
// floats above it and disappears without changing the picture's geometry.
func (screen *screenView) fullscreen() {
	c := ui.Current()
	controls := ui.NewSignal(true)
	var hide func()
	var nextReset time.Time
	reveal := func() {
		// Coalesce high-rate mouse moves while the toolbar is visible.
		now := c.Now()
		if controls.Peek() && now.Before(nextReset) {
			return
		}
		nextReset = now.Add(120 * time.Millisecond)
		if hide != nil {
			hide()
		}
		controls.Set(true)
		hide = c.After(2300*time.Millisecond, func() { controls.Set(false) })
	}
	reveal()
	ui.OnCleanup(func() { hide() })
	zoom := ui.NewSignal(float32(1))
	x, y := ui.NewSignal(float32(0)), ui.NewSignal(float32(0))
	setZoom := func(value float32) {
		zoom.Set(min(3, max(1, value)))
		x.Set(0)
		y.Set(0)
		reveal()
	}
	zoomIn := func() { setZoom(zoom.Peek() + .5) }
	zoomOut := func() { setZoom(zoom.Peek() - .5) }
	reset := func() { setZoom(1) }
	ui.Shortcut(ui.Cmd, ui.KeyEqual, zoomIn)
	ui.Shortcut(ui.Cmd, ui.KeyMinus, zoomOut)
	ui.Shortcut(ui.Cmd, ui.Key0, reset)
	var grabX, grabY float32
	canvas := ui.Box().Style(page, s.Overflow(s.Clip), s.Background(s.Hex("#05070a")), s.TextColor(white),
		s.When(func() bool { return zoom.Get() > 1 }, s.Cursor(s.CursorGrab)))
	canvas.OnPointerMove(func(float32, float32) { reveal() }).OnPointer(func(e ui.PointerEvent) {
		if e.Button != 0 {
			return
		}
		switch e.Kind {
		case ui.PointerPress:
			if e.Clicks == 2 {
				screen.toggle()
				return
			}
			reveal()
			grabX, grabY = e.X-x.Peek(), e.Y-y.Peek()
		case ui.PointerMove:
			if zoom.Peek() <= 1 {
				return
			}
			bounds := canvas.Bounds()
			w, h := screen.video.bitmap.Size()
			scale := min(bounds.W/float32(w), bounds.H/float32(h)) * zoom.Peek()
			maxX := max(0, (float32(w)*scale-bounds.W)/2)
			maxY := max(0, (float32(h)*scale-bounds.H)/2)
			x.Set(min(maxX, max(-maxX, e.X-grabX)))
			y.Set(min(maxY, max(-maxY, e.Y-grabY)))
		}
	}).Children(func() {
		ui.Box().Style(page, s.Align(s.Center), s.Justify(s.Center), s.Scale(zoom), s.X(x), s.Y(y)).Children(func() { screen.video.show(ui.Contain) })
		ui.Show(controls, func() {
			ui.Row().Style(s.Position(s.Absolute), s.Attach(s.AnchorBottom, s.AnchorBottom), s.Bottom(22),
				s.Padding(7, 10), s.Gap(4), s.Background(s.RGBA(19, 24, 33, .94)), s.Radius(15), s.BorderWidth(1), s.BorderColor(line)).
				Children(func() {
					small := s.Of(ghost, s.Width(36), s.Height(36), s.Padding(0), s.FontSize(20))
					ui.Button("−").Label("缩小").Tooltip("缩小  Ctrl+-").Style(small).OnClick(zoomOut)
					ui.Button("").Label("适应窗口").Tooltip("适应窗口  Ctrl+0").Style(ghost, s.Width(68), s.Height(36), s.Padding(0), s.FontSize(14)).OnClick(reset).Children(func() {
						ui.Text(func() string { return strconv.Itoa(int(zoom.Get()*100)) + "%" })
					})
					ui.Button("+").Label("放大").Tooltip("放大后可拖动画面  Ctrl+=").Style(small).OnClick(zoomIn)
					ui.Box().Style(s.Width(1), s.Height(18), s.Background(line), s.Margin(0, 6))
					action("退出全屏", exitFullIcon, s.Of(ghost, s.Padding(0, 10), s.Height(36), s.FontSize(14)), screen.toggle).Tooltip("退出全屏  Esc")
				})
		})
	})
}
