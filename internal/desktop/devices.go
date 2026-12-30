package desktop

import (
	"github.com/ddy314/gomeet/internal/meeting"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

var (
	up    = symbol(`<path d="m6 15 6-6 6 6"/>`)
	check = symbol(`<path d="m5 12 4.5 4.5L19 7"/>`)
)

func (a *app) applyAudio(next meeting.Audio) {
	a.audio.Set(next)
	if next.Disabled {
		a.micOn.Set(false)
	}
	if a.session != nil {
		a.session.SetAudio(next)
	}
}

func (a *app) useAudio(next meeting.Audio) {
	a.applyAudio(next)
	if err := a.save(a.preferences()); err != nil {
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
	ui.Button("").Label(label).Tooltip(label).Style(ghost, s.Justify(s.Start), s.NoShrink(true), s.Height(func() s.Length {
		if ui.Current().Size().Get().Height < 620 {
			return s.Px(32)
		}
		return s.Px(36)
	}), s.Padding(0, 12), s.Radius(12),
		s.TextColor(foreground), s.FontSize(14), s.FontWeight(s.Regular), s.When(checked, s.Background(secondaryContainer), s.TextColor(onSecondaryContainer))).OnClick(fn).Children(func() {
		ui.Text(label).Style(s.Grow(1), s.MinWidth(0), s.SingleLine(true))
		if checked {
			ui.Icon(check).Style(s.Width(18), s.Height(18), s.TextColor(highlight))
		} else {
			ui.Box().Style(s.Width(18))
		}
	})
}

func deviceGroup(glyph *ui.SVG, title, chosen string, list []meeting.Device, apply func(string)) {
	ui.Row().Style(s.Height(32), s.Gap(8), s.Padding(0, 12), s.NoShrink(true), s.TextColor(highlight)).Children(func() {
		icon(glyph, 16)
		ui.Text(title).Style(s.FontSize(14), s.FontWeight(s.Medium))
	})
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
	anchor := ui.Button("").Label("选择音频设备").Tooltip("选择扬声器和麦克风").Style(style, s.Width(44), s.Padding(0, 4, 0, 0), s.NoShrink(true),
		s.Radius(6, 24, 24, 6), s.When(open, s.Background(secondaryContainer), s.TextColor(onSecondaryContainer))).OnClick(func() { open.Set(!open.Peek()) })
	anchor.Children(func() { ui.Icon(up).Style(s.Width(17), s.Height(17), stateMotion, s.When(open, s.Rotate(180))) })
	ui.Popover(anchor, open, func(panel ui.Element) {
		panel.Style(reveal, s.Width(564), s.Background(surface), s.Radius(20), s.Padding(10, 12, 8, 12), s.Gap(0), s.BorderWidth(0), s.TextColor(foreground))
		ui.ScrollView().Style(s.MaxHeight(func() s.Length {
			height := ui.Current().Size().Get().Height
			if a.inCall.Get() {
				return s.Px(min(520, height-178))
			}
			return s.Px(min(520, height/2+48))
		})).Children(func() {
			a.withDevices(func(list meeting.Devices) {
				next := a.audio.Peek()
				apply := func() { open.Set(false); a.useAudio(next) }
				deviceGroup(volumeIcon, "选择扬声器", next.Speaker, list.Speakers, func(id string) { next.Speaker = id; apply() })
				divider()
				deviceGroup(mic, "选择麦克风", next.Microphone, list.Microphones, func(id string) { next.Microphone = id; apply() })
			})
		})
		divider()
		label := "停用电脑音频"
		if a.audio.Peek().Disabled {
			label = "启用电脑音频"
		}
		ui.Row().Style(s.Height(44), s.Gap(8)).Children(func() {
			ui.Button(label).Style(ghost, s.Height(40), s.Padding(0, 12), s.FontSize(14)).OnClick(func() { open.Set(false); a.toggleAudio() })
			ui.Spacer()
			action("音频设置", gear, textAction, func() { open.Set(false); a.settings.Set(audioTab) })
		})
	}, ui.Placement{Side: ui.SideTop, Align: s.Center, Offset: 9, EdgeMargin: 12, SwallowOutside: true})
}

func deviceSelect(title string, value *ui.Signal[string], list []meeting.Device) {
	names := make(map[string]string)
	var ids []string
	for _, d := range options(list) {
		ids = append(ids, d.ID)
		names[d.ID] = d.Name
	}
	ui.Row().Style(s.Gap(12), s.Height(44)).Children(func() {
		ui.Text(title).Style(s.Width(94), s.FontSize(16), s.FontWeight(s.Medium))
		ui.SelectNamed(value, ids, func(id string) string {
			if name, ok := names[id]; ok {
				return name
			}
			return "已选设备不可用，请重新选择"
		}).Label(title).Style(s.Height(44), s.Grow(1), s.MinWidth(0), s.Radius(8), s.FontSize(14), s.BorderColor(line))
	})
}
