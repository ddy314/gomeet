package desktop

import (
	"context"
	"image"
	"runtime"
	"strconv"

	"github.com/ddy314/gomeet/internal/capture"
	"github.com/ddy314/gomeet/internal/meeting"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

var (
	videoIcon  = symbol(`<rect x="2.5" y="5" width="13" height="14" rx="3"/><path d="m15.5 10 6-3.5v11l-6-3.5z"/>`)
	videoOff   = symbol(`<path d="M3 3l18 18M6 6H5a2 2 0 0 0-2 2v8a2 2 0 0 0 2 2h9a2 2 0 0 0 2-2M10 6h4a2 2 0 0 1 2 2v3l5-3v8l-2-1"/>`)
	screenIcon = symbol(`<rect x="2.5" y="3.5" width="19" height="14" rx="2.5"/><path d="M9 21h6m-3-3.5V21m0-7V7m-3 3 3-3 3 3"/>`)
	stopIcon   = symbol(`<rect x="5" y="5" width="14" height="14" rx="2" fill="currentColor" stroke="none"/>`)
	largeIcon  = symbol(`<path d="M4 9V4h5m6 0h5v5m0 6v5h-5m-6 0H4v-5"/>`)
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

func renderStage(state *meeting.State, focus *ui.Signal[bool]) {
	for _, peer := range state.Others {
		if peer.Screen != nil {
			sharedStage(state, peer, focus)
			return
		}
	}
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

func sharedStage(st *meeting.State, who meeting.Participant, focus *ui.Signal[bool]) {
	ui.Row().Style(s.Grow(1), s.MinHeight(0), s.Align(s.Stretch), s.Gap(12)).Children(func() {
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Background(s.Hex("#090f19")), s.Radius(14)).Children(func() {
			ui.Row().Style(s.Padding(0, 14), s.Gap(9), s.Height(42), s.NoShrink(true)).Children(func() {
				ui.Icon(screenIcon).Style(s.Width(17), s.Height(17), s.TextColor(mint))
				ui.Text(who.Name+" 的屏幕").Style(s.Grow(1), s.SingleLine(true), s.MinWidth(0), s.FontWeight(s.Medium))
				if who.ComputerSound {
					ui.Text("电脑音频").Style(s.TextColor(mint), s.FontSize(13))
				}
				ui.Button("").Label("切换专注模式").Tooltip("显示或隐藏成员").Style(ghost, s.Width(30), s.Height(30), s.Padding(0)).OnClick(func() { focus.Set(!focus.Peek()) }).Children(func() { icon(largeIcon, 17) })
			})
			ui.Box().Style(s.Grow(1), s.MinHeight(0), s.MinWidth(0), s.Align(s.Center), s.Justify(s.Center)).Children(func() { videoView(who.Screen, true) })
		})
		if !focus.Get() {
			ui.Column().Style(s.Width(174), s.Gap(9)).Children(func() {
				group := append([]meeting.Participant{st.Self}, st.Others...)
				for i, p := range group {
					ui.Box().Style(s.Grow(1), s.MinHeight(0), s.MaxHeight(143), s.Background(tile), s.Radius(12), s.Align(s.Center), s.Justify(s.Center),
						s.BorderWidth(2), s.BorderColor(s.Transparent), s.When(p.Speaking, s.BorderColor(mint))).Children(func() {
						if p.Camera != nil {
							videoView(p.Camera, false)
						}
						if p.Camera == nil {
							label := p.Name
							if i == 0 {
								label += "（我）"
							}
							ui.Row().Style(s.Gap(7), s.Padding(0, 10)).Children(func() {
								if p.Muted {
									icon(micOff, 17)
								} else {
									icon(mic, 17)
								}
								ui.Text(label).Style(s.FontSize(14), s.SingleLine(true), s.MinWidth(0))
							})
						}
					})
				}
			})
		}
	})
}

func videoView(pic *meeting.Picture, screen bool) {
	previous := pic.Frame()
	initial := previous
	label := ""
	if initial == nil {
		label = "正在连接视频…"
		initial = image.NewRGBA(image.Rect(0, 0, 1, 1))
	}
	bitmap := ui.NewBitmap(initial)
	waiting := ui.NewSignal(label)
	ui.OnFrame(func(_ ui.Frame) bool {
		if pic.Failed() {
			waiting.Set("无法解码，请检查 FFmpeg")
			return false
		}
		img := pic.Frame()
		if img != nil && img != previous {
			bitmap.Update(img)
			previous = img
			waiting.Set("")
		}
		return true
	})
	fit := ui.Cover
	if screen {
		fit = ui.Contain
	}
	ui.Image(bitmap).Fit(fit).Style(s.Position(s.Absolute), s.Left(0), s.Top(0), s.Width(s.Fill), s.Height(s.Fill))
	ui.Show(func() bool { return waiting.Get() != "" }, func() {
		ui.Text(waiting).Style(s.FontSize(13), s.TextColor(light), s.TextAlign(s.Center))
	})
}
