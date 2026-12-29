package main

import (
	"github.com/ddy314/gomeet/internal/meeting"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	generalTab = "常规"
	audioTab   = "音频"
	networkTab = "网络"
)

func (a *app) settingsButton() {
	ui.Button("").Label("设置").Tooltip("设置").OnClick(func() { a.settings.Set(generalTab) }).
		Style(ghost, s.Width(40), s.Height(40), s.Padding(0)).Children(func() { icon(gear, 22) })
}

// The dialog owns a single draft. Navigation and device refresh preserve
// edits, while Cancel and Escape discard pending changes in every section.
func (a *app) settingsPanel(initial string, panel ui.Element) {
	tab := ui.NewSignal(initial)
	msg := ui.NewSignal("")
	p := a.preferences()
	server := ui.NewSignal(p.Server)
	relay := ui.NewSignal(p.PreferRelay)
	out, in := ui.NewSignal(p.Speaker), ui.NewSignal(p.Microphone)
	muted := ui.NewSignal(!p.General.StartUnmuted)
	timer := ui.NewSignal(!p.General.HideTimer)
	confirm := ui.NewSignal(p.General.ConfirmLeave)
	save := func() {
		addr, err := meeting.Server(server.Peek())
		if err != nil {
			tab.Set(networkTab)
			msg.Set(err.Error())
			return
		}
		p.Server = addr
		p.PreferRelay = relay.Peek()
		p.Speaker, p.Microphone = out.Peek(), in.Peek()
		p.General = generalOptions{StartUnmuted: !muted.Peek(), HideTimer: !timer.Peek(), ConfirmLeave: confirm.Peek()}
		if err := a.save(p); err != nil {
			msg.Set("无法保存设置，请检查配置目录权限")
			return
		}
		if a.general.Peek().StartUnmuted != p.General.StartUnmuted && !a.inCall.Peek() {
			a.micOn.Set(p.General.StartUnmuted && !a.audio.Peek().Disabled)
		}
		a.general.Set(p.General)
		a.server.Set(p.Server)
		if a.preferRelay != p.PreferRelay && a.session != nil {
			a.session.SetPreferRelay(p.PreferRelay)
		}
		a.preferRelay = p.PreferRelay
		next := a.audio.Peek()
		next.Speaker, next.Microphone = p.Speaker, p.Microphone
		a.applyAudio(next)
		a.audioError.Set("")
		a.errText.Set("")
		a.settings.Set("")
	}

	panel.Style(s.Width(736), s.Height(450), s.Direction(s.Horizontal), s.Align(s.Stretch), s.Padding(0), s.Gap(0), s.Radius(18), s.Background(surface), s.TextColor(foreground))
	ui.Column().Style(s.Width(164), s.Background(s.Hex("#1a202c")), s.Radius(18, 0, 0, 18), s.Padding(26, 12), s.Gap(6)).Children(func() {
		ui.Text("设置").Style(s.FontWeight(s.Bold), s.FontSize(21), s.Margin(0, 14, 18, 14))
		for _, item := range []struct {
			title string
			glyph *ui.SVG
		}{{generalTab, gear}, {audioTab, mic}, {networkTab, world}} {
			ui.Button("").Label(item.title).OnClick(func() { tab.Set(item.title) }).Style(ghost, s.Justify(s.Start), s.Gap(12), s.Height(44), s.Radius(10),
				s.FontSize(15), s.FontWeight(s.Medium), s.When(func() bool { return tab.Get() == item.title }, s.Background(s.Hex("#24395c")), s.TextColor(highlight))).
				Children(func() { icon(item.glyph, 18); ui.Text(item.title) })
		}
	})
	ui.Box().Style(s.Width(1), s.Background(line))
	ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Padding(27, 28, 22, 28), s.Gap(14)).Children(func() {
		ui.Dynamic(func() {
			switch tab.Get() {
			case generalTab:
				settingsTitle("常规设置")
				preference("入会时静音", "每次入会前都可以单独调整麦克风状态。", muted)
				preference("显示会议时长", "在会议窗口右上角显示通话计时。", timer)
				preference("离开会议前确认", "点击离开会议时先询问，避免误触。", confirm)
			case audioTab:
				a.audioSection(out, in)
			case networkTab:
				settingsTitle("网络设置")
				ui.Text("信令服务器").Style(s.FontWeight(s.Semibold))
				field(server, "信令地址", "https://…workers.dev", world, save)
				ui.Text("填写 Worker 地址可跨网开会，留空使用局域网。下次入会生效。").Style(s.FontSize(14), s.TextColor(light), s.LineHeight(1.55))
				ui.Row().Style(s.Gap(10)).Children(func() {
					ui.Button("使用局域网").Style(subtle, s.FontSize(14), s.Height(38)).OnClick(func() { server.Set(""); msg.Set("") })
					if defaultServer != "" {
						ui.Button("恢复默认").Style(ghost, s.FontSize(14), s.Height(38)).OnClick(func() { server.Set(defaultServer); msg.Set("") })
					}
				})
				preference("优先使用中继", "默认直连失败后自动中继。开启后立即切换，关闭后下次入会生效。", relay)
			}
		})
		ui.Spacer()
		ui.Show(func() bool { return msg.Get() != "" }, func() { ui.Text(msg).Style(s.FontSize(13), s.TextColor(danger)) })
		ui.Box().Style(s.Height(1), s.Background(line))
		ui.Row().Style(s.Gap(10), s.Justify(s.End)).Children(func() {
			ui.Button("取消").Style(ghost, s.Height(40), s.FontSize(14)).OnClick(func() { a.settings.Set("") })
			ui.Button("保存").Style(primary, s.Height(40), s.FontSize(14), s.Width(86)).OnClick(save)
		})
	})
}

func settingsTitle(title string) {
	ui.Text(title).Style(s.FontSize(21), s.FontWeight(s.Bold), s.Margin(0, 0, 9, 0))
}

func preference(title, help string, value *ui.Signal[bool]) {
	ui.Row().Style(s.Height(66), s.Gap(12)).Children(func() {
		ui.Column().Style(s.Grow(1), s.Gap(5)).Children(func() {
			ui.Text(title).Style(s.FontWeight(s.Semibold))
			ui.Text(help).Style(s.FontSize(14), s.TextColor(light))
		})
		ui.Switch(value, "").Label(title)
	})
}

func (a *app) audioSection(out, in *ui.Signal[string]) {
	refresh := ui.NewSignal(0)
	ui.Row().Style(s.Margin(0, 0, 6, 0)).Children(func() {
		ui.Text("音频设置").Style(s.FontSize(21), s.FontWeight(s.Bold))
		ui.Spacer()
		ui.Button("刷新设备").Style(ghost, s.FontSize(14), s.Height(34), s.Padding(0, 10), s.TextColor(highlight)).OnClick(func() { refresh.Set(refresh.Peek() + 1) })
	})
	ui.Dynamic(func() {
		refresh.Get()
		a.withDevices(func(list meeting.Devices) {
			deviceSelect("扬声器", out, list.Speakers)
			deviceSelect("麦克风", in, list.Microphones)
		})
	})
	hint := "建议戴耳机避免回声。切换设备会保留当前静音状态。"
	if a.audio.Peek().Disabled {
		hint = "电脑音频已停用。保存选择后，可在音频菜单中重新启用。"
	}
	ui.Text(hint).Style(s.FontSize(14), s.TextColor(light))
}
