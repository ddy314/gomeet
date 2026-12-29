package main

import (
	"github.com/ddy314/gomeet/internal/meeting"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

var (
	up    = symbol(`<path d="m6 15 6-6 6 6"/>`)
	check = symbol(`<path d="m5 12 4.5 4.5L19 7"/>`)
)

func (a *app) useAudio(next meeting.Audio) {
	a.audio.Set(next)
	if next.Disabled {
		a.micOn.Set(false)
	}
	if a.session != nil {
		a.session.SetAudio(next)
	}
	if err := a.save(a.server.Peek()); err != nil {
		a.audioError.Set("无法保存音频设备，下次启动时需要重新选择")
	} else {
		a.audioError.Set("")
	}
}

func (a *app) toggleAudio() {
	next := a.audio.Peek()
	next.Disabled = !next.Disabled
	a.useAudio(next)
}

func options(list []meeting.Device) []meeting.Device {
	first := meeting.Device{Name: "系统默认"}
	for _, d := range list {
		if d.Default {
			first.Name += "（" + d.Name + "）"
			break
		}
	}
	return append([]meeting.Device{first}, list...)
}

// Refresh on every open. Enumerating WASAPI endpoints can block, so leave the
// UI responsive and publish the list back to the view that requested it.
func (a *app) withDevices(body func(meeting.Devices)) {
	view := ui.Current()
	list := ui.NewSignal[*meeting.Devices](nil)
	msg := ui.NewSignal("")
	go func() {
		devices, err := a.listDevices()
		view.Post(func() {
			if err != nil {
				msg.Set("读取设备失败，请检查系统音频服务后重试")
			}
			list.Set(&devices)
		})
	}()
	ui.Dynamic(func() {
		devices := list.Get()
		if devices == nil {
			ui.Text("正在读取音频设备…").Style(s.Padding(12), s.TextColor(light))
			return
		}
		if msg.Get() != "" {
			ui.Text(msg).Style(s.TextColor(danger), s.FontSize(13), s.Margin(6))
		}
		body(*devices)
	})
}

func divider() {
	ui.Box().Style(s.Height(1), s.NoShrink(true), s.Background(line), s.Margin(4, 9))
}

func menuRow(label string, checked bool, fn func()) {
	ui.Button("").Label(label).Tooltip(label).Style(ghost, s.Justify(s.Start), s.NoShrink(true), s.Height(28), s.Padding(0, 10), s.Radius(5),
		s.TextColor(foreground), s.FontSize(15), s.FontWeight(s.Regular), s.Hover(s.Background(hover))).OnClick(fn).Children(func() {
		ui.Text(label).Style(s.Grow(1), s.MinWidth(0), s.SingleLine(true))
		if checked {
			ui.Icon(check).Style(s.Width(18), s.Height(18), s.TextColor(highlight))
		} else {
			ui.Box().Style(s.Width(18))
		}
	})
}

func deviceGroup(title, chosen string, list []meeting.Device, apply func(string)) {
	ui.Text(title).Style(s.Margin(6, 10, 3, 10), s.FontSize(13), s.FontWeight(s.Bold), s.TextColor(light), s.NoShrink(true))
	found := false
	for _, d := range options(list) {
		found = found || d.ID == chosen
		menuRow(d.Name, d.ID == chosen, func() { apply(d.ID) })
	}
	if !found {
		ui.Text("已选设备不可用，请重新选择").Style(s.FontSize(13), s.TextColor(danger), s.Margin(4, 10))
	}
}

func (a *app) deviceMenu(style s.Attr) {
	open := ui.NewSignal(false)
	anchor := ui.Button("").Label("选择音频设备").Tooltip("选择扬声器和麦克风").Style(style, s.Width(38), s.Padding(0, 4, 0, 0), s.NoShrink(true),
		s.Radius(0, 24, 24, 0)).OnClick(func() { open.Set(!open.Peek()) })
	anchor.Children(func() { icon(up, 17) })
	ui.Popover(anchor, open, func(panel ui.Element) {
		panel.Style(s.Width(590), s.Background(surface), s.Radius(11), s.Padding(8), s.Gap(0), s.BorderColor(line), s.TextColor(foreground))
		ui.ScrollView().Style(s.MaxHeight(func() s.Length {
			height := ui.Current().Size().Get().Height
			if a.inCall.Get() {
				return s.Px(min(520, height-190))
			}
			return s.Px(min(520, height/2+23))
		})).Children(func() {
			a.withDevices(func(list meeting.Devices) {
				next := a.audio.Peek()
				apply := func() { open.Set(false); a.useAudio(next) }
				deviceGroup("选择扬声器", next.Speaker, list.Speakers, func(id string) { next.Speaker = id; apply() })
				divider()
				deviceGroup("选择麦克风", next.Microphone, list.Microphones, func(id string) { next.Microphone = id; apply() })
			})
		})
		divider()
		label := "停用电脑音频"
		if a.audio.Peek().Disabled {
			label = "启用电脑音频"
		}
		menuRow(label, false, func() { open.Set(false); a.toggleAudio() })
		divider()
		menuRow("音频设置", false, func() { open.Set(false); a.audioSettings.Set(true) })
	}, ui.Placement{Side: ui.SideTop, Align: s.Center, Offset: 9, EdgeMargin: 12, SwallowOutside: true})
}

func deviceSelect(title string, value *ui.Signal[string], list []meeting.Device) {
	names := make(map[string]string)
	var ids []string
	for _, d := range options(list) {
		ids = append(ids, d.ID)
		names[d.ID] = d.Name
	}
	ui.Text(title).Style(s.FontWeight(s.Semibold))
	ui.SelectNamed(value, ids, func(id string) string {
		if name, ok := names[id]; ok {
			return name
		}
		return "已选设备不可用，请重新选择"
	}).Label(title).Style(s.Height(42), s.Width(s.Fill), s.FontSize(14))
}

func (a *app) audioPanel(panel ui.Element) {
	panel.Style(s.Width(584), s.Padding(26), s.Gap(14), s.Radius(18), s.Background(surface), s.TextColor(foreground))
	ui.Text("音频设置").Style(s.FontSize(22), s.FontWeight(s.Bold))
	next := a.audio.Peek()
	out, in := ui.NewSignal(next.Speaker), ui.NewSignal(next.Microphone)
	refresh := ui.NewSignal(0)
	ui.Dynamic(func() {
		refresh.Get()
		a.withDevices(func(list meeting.Devices) {
			deviceSelect("扬声器", out, list.Speakers)
			deviceSelect("麦克风", in, list.Microphones)
		})
	})
	hint := "建议戴耳机避免回声。切换设备会保留当前静音状态。"
	if next.Disabled {
		hint = "电脑音频已停用。保存选择后，可在音频菜单中重新启用。"
	}
	ui.Text(hint).Style(s.FontSize(14), s.TextColor(light))
	ui.Row().Style(s.Gap(10), s.Margin(6, 0, 0, 0)).Children(func() {
		ui.Button("刷新设备").Style(ghost, s.Height(40), s.FontSize(14)).OnClick(func() { refresh.Set(refresh.Peek() + 1) })
		ui.Spacer()
		ui.Button("取消").Style(ghost, s.Height(40), s.FontSize(14)).OnClick(func() { a.audioSettings.Set(false) })
		ui.Button("保存").Style(primary, s.Height(40), s.FontSize(14), s.Width(86)).OnClick(func() {
			next.Speaker, next.Microphone = out.Peek(), in.Peek()
			a.useAudio(next)
			a.audioSettings.Set(false)
		})
	})
}
