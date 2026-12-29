package main

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ddy314/gomeet/internal/meeting"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

var (
	control = s.Of(button, s.Radius(24), s.Padding(0, 22), s.TextColor(white), s.FontSize(15),
		s.Background(raised), s.Hover(s.Background(s.Hex("#424f67"))), s.Pressed(s.Background(tile)))
	leaveStyle   = s.Of(control, s.Background(s.Hex("#dd3947")), s.Hover(s.Background(s.Hex("#ed4655"))), s.Pressed(s.Background(s.Hex("#ba2d39"))))
	avatarColors = []s.Color{blue, s.Hex("#7c5ad6"), s.Hex("#128578"), s.Hex("#b25727"), s.Hex("#b04f81"), s.Hex("#297eb1")}
)

func (a *app) roomView() {
	c := ui.Current()
	invite := a.state.Peek().Invite
	confirm := ui.NewSignal(false)
	copied := ui.NewSignal("")
	var reset func()
	copyInvite := func() {
		c.WriteClipboardThen(invite.URL(), func(err error) {
			if err != nil {
				copied.Set("复制失败")
			} else {
				copied.Set("已复制")
			}
			if reset != nil {
				reset()
			}
			reset = c.After(2*time.Second, func() { copied.Set("") })
		})
	}
	ui.OnCleanup(func() {
		if reset != nil {
			reset()
		}
	})
	muted := func() bool { return a.state.Get().Self.Muted }
	toggle := func() {
		if a.settings.Peek() != "" {
			return
		}
		if a.audio.Peek().Disabled {
			a.toggleAudio()
			return
		}
		if a.session != nil {
			a.session.ToggleMic()
		}
	}
	ui.Shortcut(ui.Cmd, ui.KeyM, toggle)
	exitName := "离开会议"
	if a.state.Peek().Hosting {
		exitName = "结束会议"
	}
	exit := func() {
		state := a.state.Peek()
		if a.general.Peek().ConfirmLeave || (state.Hosting && len(state.Others) > 0) {
			confirm.Set(true)
			return
		}
		a.leave()
	}
	ui.Column().Style(page, s.Background(dark), s.Padding(0, 22), s.TextColor(white)).Children(func() {
		ui.Row().Style(s.Height(76), s.Gap(14), s.Padding(0, 6)).Children(func() {
			brand(white)
			ui.Box().Style(s.Width(1), s.Height(19), s.Margin(0, 6), s.Background(s.Hex("#424b5b")))
			if invite.Tailnet() {
				icon(tailscaleIcon, 18)
				ui.Text("Tailscale 会议").Style(s.TextColor(mint))
			} else if invite.Local() {
				ui.Text("局域网会议").Style(s.TextColor(light))
			} else {
				ui.Text("会议号  " + invite.DisplayCode()).Style(s.TextColor(light))
			}
			ui.Spacer()
			icon(users, 19)
			ui.Text(func() string { return fmt.Sprintf("%d 人", 1+len(a.state.Get().Others)) })
			ui.Box().Style(s.Width(1), s.Height(18), s.Background(s.Hex("#424b5b")))
			ui.Show(func() bool { return !a.general.Get().HideTimer }, func() {
				ui.Box().Style(s.Width(8), s.Height(8), s.Background(mint), s.Radius(4))
				ui.Text(a.elapsed).Style(s.FontWeight(s.Medium), s.FontSize(16))
			})
			a.settingsButton()
		})
		ui.Dynamic(func() {
			state := a.state.Get()
			if len(state.Others) == 0 {
				waiting(state)
				return
			}
			n := 1 + len(state.Others)
			cols := 2
			if n > 4 {
				cols = 3
			}
			ui.Box().Style(s.Grow(1), s.MinHeight(0), s.Columns(s.Repeat(cols, s.Fr(1))),
				s.Rows(s.Repeat((n+cols-1)/cols, s.Fr(1))), s.Gap(12)).Children(func() {
				participant(state.Self, 0)
				for i, p := range state.Others {
					participant(p, i+1)
				}
			})
		})
		ui.Dynamic(func() {
			state := a.state.Get()
			warning := state.Warning
			if warning == "" {
				warning = a.audioError.Get()
			}
			for _, p := range state.Others {
				if p.Status == meeting.Failed && warning == "" {
					if state.Invite.Tailnet() {
						warning = "语音未连接，请确认双方都在使用支持 Tailscale 的版本。"
					} else {
						warning = "有成员无法直连，请检查网络或尝试 Tailscale 会议。"
					}
				}
			}
			if warning != "" {
				ui.Text(warning).Style(s.Margin(10, 0, 0, 0), s.FontSize(14), s.TextColor(s.Hex("#ffcd91")), s.TextAlign(s.Center))
			}
		})
		ui.Row().Style(s.Height(96), s.Gap(14), s.Justify(s.Center)).Children(func() {
			micLabel := func() string {
				if a.audio.Get().Disabled {
					return "启用电脑音频"
				}
				if muted() {
					return "打开麦克风"
				}
				return "静音"
			}
			ui.Row().Style(s.Gap(1)).Children(func() {
				ui.Button("").Label(micLabel).Tooltip("切换麦克风  Ctrl+M").OnClick(toggle).
					Style(control, s.Width(148), s.Padding(0, 6, 0, 14), s.Radius(24, 0, 0, 24), s.When(muted, s.TextColor(s.Hex("#ffaeb0")))).Children(func() {
					ui.Show(muted, func() { icon(micOff, 20) }, func() { icon(mic, 20) })
					ui.Text(micLabel)
				})
				a.deviceMenu(control)
			})
			ui.Button("").Label("复制邀请").Style(control, s.Width(144)).OnClick(copyInvite).Children(func() {
				icon(copyIcon, 19)
				ui.Text(func() string {
					if copied.Get() != "" {
						return copied.Get()
					}
					return "复制邀请"
				})
			})
			action(exitName, hangup, leaveStyle, exit)
		})
	})
	ui.Dialog(confirm, func(panel ui.Element) {
		panel.Style(s.Padding(26), s.Gap(20), s.Radius(16), s.Background(surface))
		title, label := "离开会议？", "确认离开"
		if a.state.Peek().Hosting {
			title, label = "结束局域网会议？", "确认结束"
			if a.state.Peek().Invite.Tailnet() {
				title = "结束 Tailscale 会议？"
			}
		}
		ui.Text(title).Style(s.FontSize(19), s.FontWeight(s.Bold))
		if a.state.Peek().Hosting {
			ui.Text("你是本次会议的发起人，结束后所有人都会离开。")
		}
		ui.Row().Style(s.Gap(12), s.Justify(s.End)).Children(func() {
			ui.Button("取消").Style(ghost, s.Height(40)).OnClick(func() { confirm.Set(false) })
			ui.Button(label).Style(leaveStyle, s.Height(40), s.Radius(10)).OnClick(a.leave)
		})
	})
}

func waiting(state *meeting.State) {
	ui.Column().Style(s.Grow(1), s.MinHeight(0), s.Background(tile), s.Radius(20), s.Gap(16), s.Padding(24),
		s.Align(s.Center), s.Justify(s.Center)).Children(func() {
		avatar(state.Self, 0)
		ui.Text("等待朋友加入").Style(s.FontSize(23), s.FontWeight(s.Semibold))
		hint := "复制邀请发给朋友，对方粘贴到 GoMeet 即可加入"
		if state.Invite.Tailnet() {
			hint = "请将完整邀请发给可以通过 Tailscale 访问本机的朋友"
		} else if state.Invite.Local() {
			hint = "复制邀请发给同一局域网的朋友，对方粘贴到 GoMeet 即可加入"
		}
		if strings.HasPrefix(state.Invite.Server, "ws://127.") || strings.HasPrefix(state.Invite.Server, "ws://localhost:") {
			hint = "当前是本机地址，只有这台电脑能使用此邀请"
		}
		ui.Text(hint).Style(s.TextColor(light), s.FontSize(14))
		size := 14
		if state.Invite.Tailnet() {
			size = 12
		}
		ui.TextInput(ui.NewSignal(state.Invite.URL())).ReadOnly(true).Label("完整邀请").
			Style(s.Width(s.Fill), s.MaxWidth(716), s.Height(40), s.FontSize(size), s.TextAlign(s.Center), s.Radius(10), s.BorderWidth(0), s.Background(dark), s.TextColor(light))
		nameTag(state.Self, true)
	})
}

func participant(member meeting.Participant, index int) {
	border := s.Transparent
	if member.Speaking {
		border = mint
	}
	ui.Box().Style(s.MinHeight(0), s.MinWidth(0), s.Radius(18), s.Background(tile), s.BorderWidth(2), s.BorderColor(border),
		s.Align(s.Center), s.Justify(s.Center)).Children(func() {
		avatar(member, index)
		nameTag(member, index == 0)
		if member.Status == meeting.Connected && member.Path != "" {
			ui.Text(member.Path).Style(s.Position(s.Absolute), s.Right(14), s.Top(12), s.TextColor(mint), s.FontSize(13))
		} else if member.Status != "" && member.Status != meeting.Connected {
			ui.Text(member.Status).Style(s.Position(s.Absolute), s.Right(14), s.Top(12), s.TextColor(s.Hex("#ffcf91")), s.FontSize(13))
		}
	})
}

func avatar(member meeting.Participant, index int) {
	initial, _ := utf8.DecodeRuneInString(member.Name)
	col := avatarColors[index%len(avatarColors)]
	ring := s.Transparent
	if member.Speaking {
		ring = mint
	}
	ui.Box().Style(s.Width(96), s.Height(96), s.Radius(48), s.BorderWidth(3), s.BorderColor(ring),
		s.Background(col), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
		ui.Text(strings.ToUpper(string(initial))).Style(s.FontSize(38), s.FontWeight(s.Semibold), s.TextColor(white))
	})
}

func nameTag(p meeting.Participant, self bool) {
	label := p.Name
	if self {
		label += "（我）"
	}
	ui.Row().Style(s.Position(s.Absolute), s.Left(16), s.Bottom(15), s.Right(14), s.Gap(8)).Children(func() {
		if p.Muted {
			ui.Icon(micOff).Style(s.FontSize(18), s.TextColor(s.Hex("#ffaeb0")))
		} else if p.Speaking {
			ui.Icon(mic).Style(s.FontSize(18), s.TextColor(mint))
		} else {
			icon(mic, 18)
		}
		ui.Text(label).Style(s.FontSize(15), s.FontWeight(s.Medium), s.SingleLine(true), s.TextColor(white))
	})
}
