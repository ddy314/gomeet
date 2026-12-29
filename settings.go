package main

import (
	"strings"

	"github.com/ddy314/gomeet/internal/meeting"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	generalTab = "常规"
	audioTab   = "音频"
	networkTab = "网络"
	tailTab    = "Tailscale"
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
	route := ui.NewSignal(p.Route)
	hostTail := ui.NewSignal(p.Tail.Enabled || a.setupTail)
	a.setupTail = false
	system := ui.NewSignal(p.Tail.System)
	address := ui.NewSignal(p.Tail.Address)
	proxyPort := ui.NewSignal(p.Tail.ProxyPort)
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
		p.Tail = meeting.TailOptions{Enabled: hostTail.Peek(), System: system.Peek(), Address: strings.TrimSpace(address.Peek()), ProxyPort: strings.TrimSpace(proxyPort.Peek())}
		if e := p.Tail.Validate(); e != nil {
			tab.Set(tailTab)
			msg.Set(e.Error())
			return
		}
		p.Route = route.Peek()
		p.Server = addr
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
		a.tail.Set(p.Tail)
		a.route.Set(p.Route)
		a.server.Set(p.Server)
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
		}{{generalTab, gear}, {audioTab, mic}, {networkTab, world}, {tailTab, tailscaleIcon}} {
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
			case tailTab:
				tailSection(hostTail, system, address, proxyPort, save)
			case networkTab:
				settingsTitle("网络设置")
				ui.Text("信令服务器").Style(s.FontWeight(s.Semibold))
				field(server, "信令地址", "https://…workers.dev", world, save)

				ui.Row().Style(s.Gap(10)).Children(func() {
					ui.Button("使用局域网").Style(subtle, s.FontSize(14), s.Height(38)).OnClick(func() { server.Set(""); msg.Set("") })
					if defaultServer != "" {
						ui.Button("恢复默认").Style(ghost, s.FontSize(14), s.Height(38)).OnClick(func() { server.Set(defaultServer); msg.Set("") })
					}
				})
				ui.Text("在线会议语音路径").Style(s.FontWeight(s.Semibold))
				ui.Row().Style(s.Gap(8)).Children(func() {
					for _, opt := range []struct{ label, mode string }{{"系统默认", meeting.System}, {"直连 IPv4", meeting.Direct4}, {"直连 IPv6", meeting.Direct6}, {"双栈直连", meeting.Dual}} {
						ui.Button("").Label(opt.label).Style(subtle, s.FontSize(14), s.Height(38), s.Padding(0, 13), s.Gap(5),
							s.When(func() bool { return route.Get() == opt.mode }, s.Background(blue), s.TextColor(white))).OnClick(func() { route.Set(opt.mode) }).Children(func() {
							ui.Show(func() bool { return route.Get() == opt.mode }, func() { icon(check, 16) })
							ui.Text(opt.label)
						})
					}
				})
				ui.Text("直连会绕过代理，参会者可能看到你的真实 IP。信令沿用系统网络。下次入会生效。").Style(s.FontSize(13), s.TextColor(light), s.LineHeight(1.4))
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

var tailscaleIcon = symbol(`<circle cx="5" cy="6" r="2.5"/><circle cx="19" cy="6" r="2.5"/><circle cx="12" cy="18" r="2.5"/><path d="M7.5 6h9M6.4 8.2l4.3 7.5m2.6 0 4.3-7.5"/>`)

func tailSection(host, system *ui.Signal[bool], address, port *ui.Signal[string], save func()) {
	settingsTitle("Tailscale 会议")
	ui.Row().Style(s.Gap(12)).Children(func() {
		ui.Column().Style(s.Grow(1), s.Gap(4)).Children(func() {
			ui.Text("通过 Tailscale 新建会议").Style(s.FontWeight(s.Semibold))
			ui.Text("加入会议只需粘贴完整邀请，无需打开此开关。").Style(s.FontSize(13), s.TextColor(light))
		})
		ui.Switch(host, "").Label("通过 Tailscale 新建会议")
	})
	ui.Row().Style(s.Gap(10)).Children(func() {
		for _, opt := range []struct {
			title  string
			direct bool
		}{{"FlClash 内置", false}, {"独立客户端", true}} {
			ui.Button("").Label(opt.title).Style(subtle, s.Grow(1), s.Height(38), s.Gap(6), s.FontSize(14),
				s.When(func() bool { return system.Get() == opt.direct }, s.Background(blue), s.TextColor(white))).OnClick(func() { system.Set(opt.direct) }).Children(func() {
				ui.Show(func() bool { return system.Get() == opt.direct }, func() { icon(check, 16) })
				ui.Text(opt.title)
			})
		}
	})
	ui.Row().Style(s.Gap(12)).Children(func() {
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(6)).Children(func() {
			ui.Text("本机 Tailscale IPv4（发起人填写）").Style(s.FontSize(14), s.FontWeight(s.Medium))
			field(address, "本机 Tailscale IPv4", "100.x.x.x", tailscaleIcon, save)
		})
		ui.Show(func() bool { return !system.Get() }, func() {
			ui.Column().Style(s.Width(158), s.Gap(6)).Children(func() {
				ui.Text("本机混合端口").Style(s.FontSize(14), s.FontWeight(s.Medium))
				field(port, "FlClash 混合端口", "默认 7890", world, save)
			})
		})
	})
	ui.Text(func() string {
		if system.Get() {
			return "请先连接 Tailscale，并确认朋友能访问你的设备。会议使用 TCP " + meeting.TailPort + "，发起人离开后会议结束。"
		}
		return "发起人请在 FlClash 的 Tailscale 入站设置中放行 TCP " + meeting.TailPort + "。参会者需有设备访问权限。会议不经过 Worker。"
	}).Style(s.FontSize(13), s.TextColor(light), s.LineHeight(1.5))
}
