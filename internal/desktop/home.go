package desktop

import (
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func (a *app) home() {
	ui.Column().Style(page, s.Background(dark)).Children(func() {
		ui.Row().Style(s.Height(80), s.Padding(0, 32)).Children(func() {
			brand(foreground)
			ui.Spacer()
			if a.updates != nil {
				ui.Text(a.updates.banner).Style(s.FontSize(13), s.TextColor(highlight), s.Margin(0, 18, 0, 0))
			}
			ui.Text(a.clock).Style(s.FontSize(15), s.TextColor(light), s.FontWeight(s.Medium))
			ui.Box().Style(s.Width(1), s.Height(19), s.Background(line), s.Margin(0, 15, 0, 21))
			a.settingsButton()
		})
		ui.Column().Style(s.Grow(1), s.Align(s.Center), s.Justify(s.Center), s.Padding(0, 40, 48, 40)).Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.MaxWidth(960), s.Gap(scaledGap)).Children(func() {
				a.preview()
				ui.Column().Style(s.Grow(1), s.MaxWidth(360), s.MinWidth(310), s.Gap(14)).Children(func() {
					ui.Text("开始会议").Style(s.FontSize(28), s.FontWeight(s.Medium), s.TextColor(foreground), s.Margin(0, 0, 6, 0))
					field(a.name, "昵称", "输入你的昵称", user, func() { a.connect(true) })
					action("新建会议", plus, primary, func() { a.connect(true) })
					ui.Row().Style(s.Gap(15), s.Margin(3, 0)).Children(func() {
						ui.Box().Style(s.Grow(1), s.Height(1), s.Background(line))
						ui.Text("或").Style(s.FontSize(13), s.TextColor(light))
						ui.Box().Style(s.Grow(1), s.Height(1), s.Background(line))
					})
					field(a.input, "会议号", "输入会议号或粘贴邀请链接", numberIcon, func() { a.connect(false) })
					action("加入会议", enterIcon, subtle, func() { a.connect(false) })
					ui.Show(func() bool { return a.audioError.Get() != "" }, func() { ui.Text(a.audioError).Style(s.FontSize(13), s.TextColor(danger)) })
					ui.Show(func() bool { return a.errText.Get() != "" }, func() {
						ui.Text(a.errText).Style(s.FontSize(13), s.TextColor(danger))
					})
				})
			})
		})
	})

	ui.Dialog(a.busy, func(panel ui.Element) {
		panel.Style(dialog, s.Align(s.Center))
		ui.Spinner().Style(s.Width(28), s.Height(28), s.TextColor(highlight))
		ui.Text("正在连接会议…")
		ui.Button("取消连接").Style(textAction).OnClick(a.leave)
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
	ui.Column().Style(s.Grow(1.48), s.MinWidth(0), s.Height(392), s.Justify(s.End), s.Padding(22)).
		Draw(func(p *ui.Painter, r ui.Rect) {
			p.Clip(r, 28, func() { p.Image(lake, r, ui.Cover) })
		}).Children(func() {
		ui.Row().Style(s.Gap(12)).Children(func() {
			ui.Text(func() string {
				if n := strings.TrimSpace(a.name.Get()); n != "" {
					return n
				}
				return "我"
			}).Style(s.SingleLine(true), s.FontSize(18), s.FontWeight(s.Semibold), s.TextColor(white), s.Grow(1))
			style := s.Of(button, s.Height(40), s.Padding(0, 12, 0, 15), s.Radius(22, 6, 6, 22), s.FontSize(14), s.FontWeight(s.Medium), s.TextColor(white), s.NoShrink(true),
				s.Background(s.RGBA(11, 29, 56, .76)), s.Hover(s.Background(s.RGBA(11, 29, 56, .92))), s.Pressed(s.Background(dark)))
			ui.Row().Style(s.Gap(2), s.NoShrink(true)).Children(func() {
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
