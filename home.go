package main

import (
	"strings"

	"github.com/ddy314/gomeet/internal/meeting"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func (a *app) home() {
	openSettings := func() { a.settings.Set(true) }
	ui.Column().Style(page, s.Background(dark)).Children(func() {
		ui.Row().Style(s.Height(84), s.Padding(0, 36)).Children(func() {
			brand(white)
			ui.Spacer()
			ui.Text(a.clock).Style(s.FontSize(15), s.TextColor(light), s.FontWeight(s.Medium))
			ui.Box().Style(s.Width(1), s.Height(19), s.Background(line), s.Margin(0, 15, 0, 21))
			ui.Button("").Label("设置").Tooltip("设置").OnClick(openSettings).
				Style(ghost, s.Width(40), s.Height(40), s.Padding(0)).Children(func() { icon(gear, 22) })
		})
		ui.Column().Style(s.Grow(1), s.Align(s.Center), s.Justify(s.Center), s.Padding(0, 44, 56, 44)).Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.MaxWidth(960), s.Gap(scaledGap)).Children(func() {
				a.preview()
				ui.Column().Style(s.Grow(1), s.MaxWidth(360), s.MinWidth(310), s.Gap(16)).Children(func() {
					ui.Row().Style(s.Margin(0, 0, 10, 0)).Children(func() {
						ui.Text("语音会议").Style(s.FontSize(29), s.FontWeight(s.Bold), s.TextColor(foreground))
						ui.Spacer()
						ui.Button("").Label("网络模式").OnClick(openSettings).Style(ghost, s.Height(34), s.Padding(0, 5), s.Gap(5), s.FontSize(13), s.FontWeight(s.Regular)).Children(func() {
							ui.Show(func() bool { return a.server.Get() == "" }, func() { icon(wifi, 16); ui.Text("局域网") }, func() { icon(world, 16); ui.Text("在线会议") })
							icon(arrow, 14)
						})
					})
					field(a.name, "昵称", "输入你的昵称", user, func() { a.connect(true) })
					action("新建会议", plus, primary, func() { a.connect(true) })
					ui.Row().Style(s.Gap(15), s.Margin(3, 0)).Children(func() {
						ui.Box().Style(s.Grow(1), s.Height(1), s.Background(line))
						ui.Text("或").Style(s.FontSize(13), s.TextColor(light))
						ui.Box().Style(s.Grow(1), s.Height(1), s.Background(line))
					})
					field(a.input, "会议邀请", "输入会议号或粘贴邀请", link, func() { a.connect(false) })
					action("加入会议", nil, subtle, func() { a.connect(false) })
					ui.Show(func() bool { return a.audioError.Get() != "" }, func() { ui.Text(a.audioError).Style(s.FontSize(13), s.TextColor(danger)) })
					ui.Show(func() bool { return a.errText.Get() != "" }, func() {
						ui.Text(a.errText).Style(s.FontSize(13), s.TextColor(danger))
					})
				})
			})
		})
	})
	ui.Dialog(a.settings, a.settingsPanel)
	ui.Dialog(a.busy, func(panel ui.Element) {
		panel.Style(s.Background(surface), s.Align(s.Center), s.Gap(18), s.Padding(26))
		ui.Spinner().Style(s.Width(28), s.Height(28), s.TextColor(blue))
		ui.Text("正在连接会议…")
		ui.Button("取消连接").OnClick(a.leave)
	})
	ui.Effect(func() {
		if !a.busy.Get() && !a.inCall.Get() && a.session != nil {
			a.stop()
		}
	})
}

func scaledGap() float32 {
	width := ui.Current().Size().Get().Width
	return min(68, max(32, (width-640)/6))
}

func (a *app) preview() {
	ui.Column().Style(s.Grow(1.48), s.MinWidth(0), s.Height(378), s.Justify(s.End), s.Padding(22)).
		Draw(func(p *ui.Painter, r ui.Rect) {
			p.Clip(r, 22, func() { p.Image(lake, r, ui.Cover) })
		}).Children(func() {
		ui.Row().Style(s.Gap(12)).Children(func() {
			ui.Text(func() string {
				if n := strings.TrimSpace(a.name.Get()); n != "" {
					return n
				}
				return "我"
			}).Style(s.SingleLine(true), s.FontSize(18), s.FontWeight(s.Semibold), s.TextColor(white), s.Grow(1))
			style := s.Of(button, s.Height(40), s.Padding(0, 12, 0, 15), s.Radius(22, 0, 0, 22), s.FontSize(14), s.FontWeight(s.Medium), s.TextColor(white), s.NoShrink(true),
				s.Background(s.RGBA(11, 29, 56, .76)), s.Hover(s.Background(s.RGBA(11, 29, 56, .92))), s.Pressed(s.Background(dark)))
			ui.Row().Style(s.Gap(1), s.NoShrink(true)).Children(func() {
				ui.Button("").Label("入会麦克风").Tooltip("切换入会时的麦克风状态").OnClick(func() {
					if a.audio.Peek().Disabled {
						a.toggleAudio()
						return
					}
					a.micOn.Set(!a.micOn.Peek())
				}).Style(style).Children(func() {
					ui.Show(a.micOn, func() { icon(mic, 18) }, func() { icon(micOff, 18) })
					ui.Text(func() string {
						if a.audio.Get().Disabled {
							return "启用电脑音频"
						}
						if a.micOn.Get() {
							return "入会时开麦"
						}
						return "入会时静音"
					})
				})
				a.deviceMenu(style)
			})
		})
	})
}

func (a *app) settingsPanel(panel ui.Element) {
	server := ui.NewSignal(a.server.Peek())
	msg := ui.NewSignal("")
	save := func() {
		value, err := meeting.Server(server.Peek())
		if err != nil {
			msg.Set(err.Error())
			return
		}
		if err := a.save(value); err != nil {
			msg.Set("无法保存设置，请检查配置目录权限")
			return
		}
		a.server.Set(value)
		a.settings.Set(false)
		a.errText.Set("")
	}
	panel.Style(s.Width(460), s.Padding(28), s.Gap(16), s.Radius(18), s.Background(surface))
	ui.Text("会议设置").Style(s.FontSize(22), s.FontWeight(s.Bold))
	ui.Text("信令服务器").Style(s.FontWeight(s.Semibold), s.Margin(8, 0, 0, 0))
	field(server, "信令地址", "https://…workers.dev", world, save)
	ui.Text("跨网开会请使用 Cloudflare Worker 地址。留空时只在局域网内创建会议。收到完整邀请后可直接粘贴加入。").Style(s.FontSize(14), s.TextColor(light), s.LineHeight(1.55))
	ui.Button("音频设置").Style(subtle, s.FontSize(14), s.Height(38)).OnClick(func() { a.settings.Set(false); a.audioSettings.Set(true) })
	ui.Show(func() bool { return msg.Get() != "" }, func() { ui.Text(msg).Style(s.FontSize(13), s.TextColor(danger)) })
	ui.Row().Style(s.Gap(10), s.Margin(6, 0, 0, 0)).Children(func() {
		if defaultServer != "" {
			ui.Button("恢复默认").Style(ghost, s.FontSize(14), s.Height(40), s.Padding(0, 4)).OnClick(func() { server.Set(defaultServer); save() })
		}
		ui.Button("使用局域网").Style(ghost, s.FontSize(14), s.Height(40), s.Padding(0, 4)).OnClick(func() { server.Set(""); save() })
		ui.Spacer()
		ui.Button("取消").Style(ghost, s.FontSize(14), s.Height(40)).OnClick(func() { a.settings.Set(false) })
		ui.Button("保存").Style(primary, s.FontSize(14), s.Height(40), s.Width(86)).OnClick(save)
	})
}
