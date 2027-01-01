package desktop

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
	control      = s.Of(button, s.TextColor(foreground), s.Background(raised), s.Hover(s.Background(hover)), s.Pressed(s.Background(line)))
	leaveStyle   = s.Of(button, s.Background(danger), s.TextColor(onDanger), s.Hover(s.Background(s.Hex("#ffcac2"))), s.Pressed(s.Background(s.Hex("#ff978c"))))
	avatarColors = []s.Color{highlight, s.Hex("#d6bbff"), mint, s.Hex("#ffb78b"), s.Hex("#ffb1d5"), s.Hex("#9cd6f9")}
)

func (a *app) roomView() {
	c := ui.Current()
	invite := a.state.Peek().Invite
	confirm := ui.NewSignal(false)
	shareOpen := ui.NewSignal(false)
	ui.Dialog(shareOpen, func(panel ui.Element) { a.sharePanel(shareOpen, panel) })
	copied := ui.NewSignal("")
	copiedKind := ui.NewSignal("")
	var reset func()
	copyInvitation := func(kind, value string) {
		c.WriteClipboardThen(value, func(err error) {
			copiedKind.Set(kind)
			if err != nil {
				copied.Set("复制失败")
			} else {
				copied.Set("已复制")
			}
			if reset != nil {
				reset()
			}
			reset = c.After(2*time.Second, func() { copied.Set(""); copiedKind.Set("") })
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
	exit := func() {
		if a.general.Peek().ConfirmLeave {
			confirm.Set(true)
			return
		}
		a.leave()
	}
	a.withScreen(func(screen *screenView) {
		ui.Column().Style(page, s.Background(dark), s.Padding(0, 16), s.TextColor(foreground)).Children(func() {
			ui.Row().Style(s.Height(68), s.Gap(12), s.Padding(0, 4, 0, 8)).Children(func() {
				ui.Show(func() bool { return c.Size().Get().Width >= 960 }, func() {
					brand(foreground)
					ui.Box().Style(s.Width(1), s.Height(20), s.Margin(0, 8), s.Background(line))
				})
				ui.Text(invite.DisplayCode()).Style(s.FontSize(17), s.LetterSpacing(.6), s.FontWeight(s.Medium))
				for _, kind := range []string{"复制邀请链接", "复制会议号"} {
					ui.Button("").Label(kind).Style(textAction, feedback, s.Padding(0, 6), s.NoShrink(true)).OnClick(func() {
						value := invite.Code
						if kind == "复制邀请链接" {
							value = invite.URL()
						}
						copyInvitation(kind, value)
					}).Children(func() {
						ui.Show(func() bool { return copiedKind.Get() == kind && copied.Get() == "已复制" }, func() { icon(check, 18) }, func() { icon(copyIcon, 18) })
						ui.Text(func() string {
							if copiedKind.Get() == kind && copied.Get() != "" {
								return copied.Get()
							}
							return kind
						})
					})
				}
				ui.Spacer()
				ui.Row().Style(s.Gap(8), s.TextColor(light)).Children(func() {
					icon(users, 18)
					ui.Text(func() string { return fmt.Sprintf("%d 人", 1+len(a.state.Get().Others)) })
				})
				ui.Show(func() bool { return !a.general.Get().HideTimer }, func() {
					ui.Box().Style(s.Width(1), s.Height(16), s.Margin(0, 4), s.Background(line))
					ui.Box().Style(s.Width(8), s.Height(8), s.Background(mint), s.Radius(4))
					ui.Text(a.elapsed).Style(s.FontWeight(s.Medium), s.FontSize(16))
				})
				a.linkButton()
				a.settingsButton()
			})
			// Speaking notifications must not reset a pending audio toggle.
			type shareState struct{ active, pending, sound, disabled bool }
			ui.DynamicOn(func() shareState {
				self := a.state.Get().Self
				return shareState{self.Screen != nil, self.ScreenPending, self.ComputerSound, a.audio.Get().Disabled}
			}, func(st shareState) {
				if st.active {
					a.sharingBar(st.pending, st.sound, st.disabled)
				}
			})
			if screen == nil {
				a.renderStage()
			} else {
				a.sharedStage(screen)
			}
			ui.Dynamic(func() {
				state := a.state.Get()
				warning := state.Warning
				if warning == "" {
					warning = a.audioError.Get()
				}
				for _, p := range state.Others {
					if p.Status == meeting.Failed && warning == "" {
						warning = "语音连接中断，请重新加入会议。"
					}
				}
				if warning != "" {
					ui.Text(warning).Style(s.Margin(10, 0, 0, 0), s.FontSize(14), s.TextColor(s.Hex("#ffcd91")), s.TextAlign(s.Center))
				}
			})
			ui.Row().Style(s.Height(96), s.Gap(12), s.Justify(s.Center)).Children(func() {
				micLabel := func() string {
					if a.audio.Get().Disabled {
						return "启用电脑音频"
					}
					if muted() {
						return "打开麦克风"
					}
					return "静音"
				}
				ui.Row().Style(s.Gap(2)).Children(func() {
					ui.Button("").Label(micLabel).Tooltip(func() string { return micLabel() + "  Ctrl+M" }).OnClick(toggle).
						Style(callButton, s.Width(58), s.Radius(26, 6, 6, 26), s.When(muted, s.TextColor(danger), s.Background(dangerContainer), s.Hover(s.Background(s.Hex("#814442"))))).Children(func() {
						ui.Show(muted, func() { icon(micOff, 23) }, func() { icon(mic, 23) })
					})
					a.deviceMenu(callButton)
				})
				a.videoControls(shareOpen)
				a.volumeButton()
				ui.Box().Style(s.Width(1), s.Height(24), s.Margin(0, 6), s.Background(line))
				ui.Button("").Label("离开会议").Tooltip("离开会议").Style(leaveStyle, feedback, s.Width(72), s.Height(52), s.Radius(26), s.Padding(0), s.Pressed(s.Radius(17))).OnClick(exit).Children(func() { icon(hangup, 27) })
			})
		})
	})
	ui.Dialog(confirm, func(panel ui.Element) {
		panel.Style(dialog, reveal, s.Width(360))
		ui.Text("离开会议？").Style(s.FontSize(24), s.FontWeight(s.Regular))
		ui.Row().Style(s.Gap(12), s.Justify(s.End)).Children(func() {
			ui.Button("取消").Style(ghost, s.Height(40)).OnClick(func() { confirm.Set(false) })
			ui.Button("确认离开").Style(leaveStyle, s.Height(40)).OnClick(a.leave)
		})
	})
}

func (a *app) voiceStage() {
	ui.Column().Style(s.Grow(1), s.MinHeight(0), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
		ui.Row().Style(s.Position(s.Absolute), s.Top(12), s.Left(0), s.Right(0), s.Justify(s.Center)).Children(func() {
			ui.DynamicOn(func() string {
				for _, p := range a.members() {
					if p.Speaking && !p.Muted {
						return p.Name
					}
				}
				return ""
			}, func(name string) {
				if name == "" {
					return
				}
				ui.Row().Style(s.Height(36), s.Gap(8), s.Radius(18), s.Padding(0, 16), s.Background(mintContainer), s.TextColor(mint), reveal).Children(func() {
					icon(wave, 18)
					ui.Text(name+" 正在说话").Style(s.FontSize(14), s.SingleLine(true), s.MaxWidth(320))
				})
			})
		})
		ui.Row().Style(s.Width(s.Fill), s.MaxWidth(590), s.When(func() bool { return len(a.state.Get().Others) > 2 }, s.Padding(36, 0, 0, 0)), s.Wrap(true), s.Gap(24), s.Justify(s.Center), s.AlignContent(s.Center)).Children(func() {
			ui.ForStore(a.members, func(p meeting.Participant) string { return p.ID }, func(peer *ui.Store[meeting.Participant]) {
				id := ui.Untrack(func() string { return peer.Get().ID })
				index := 0
				for i, p := range a.state.Peek().Others {
					if p.ID == id {
						index = i + 1
						break
					}
				}
				ui.Column().Style(s.Width(160), s.NoShrink(true), s.Gap(10), s.Align(s.Center), reveal).Children(func() {
					avatar(peer, index)
					ui.Dynamic(func() { member := peer.Get(); nameTag(member, index == 0, false) })
					ui.Show(func() bool { return len(a.state.Get().Others) == 0 }, func() {
						ui.Text("等待朋友加入").Style(s.TextColor(light), s.FontSize(14), reveal)
					})
					ui.DynamicOn(func() string { return string(peer.Get().Status) }, func(status string) {
						if status != "" && status != string(meeting.Connected) {
							ui.Text(status).Style(s.FontSize(13), s.TextColor(s.Hex("#ffcf91")))
						}
					})
				})
			})
		})
	})
}

func participant(peer *ui.Store[meeting.Participant], index int) {
	ui.Box().Style(s.MinHeight(0), s.MinWidth(0), s.Radius(20), s.Background(tile), s.BorderWidth(2), s.BorderColor(s.Transparent), stateMotion,
		s.When(func() bool { return peer.Get().Speaking }, s.BorderColor(mint)), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
		ui.DynamicOn(func() *meeting.Picture { return peer.Get().Camera }, func(pic *meeting.Picture) {
			if pic != nil {
				newPlayer(pic).show(ui.Cover)
			} else {
				avatar(peer, index)
			}
		})
		ui.Dynamic(func() {
			member := peer.Get()
			nameTag(member, index == 0, true)
			if member.Status != "" && member.Status != meeting.Connected {
				ui.Text(member.Status).Style(s.Position(s.Absolute), s.Right(14), s.Top(12), s.TextColor(s.Hex("#ffcf91")), s.FontSize(13))
			}
		})
	})
}

func avatar(peer *ui.Store[meeting.Participant], index int) {
	speaking := func() bool { return peer.Get().Speaking && !peer.Get().Muted }
	col := avatarColors[index%len(avatarColors)]
	ui.Box().Style(s.Width(84), s.Height(84), s.Radius(42), s.Align(s.Center), s.Justify(s.Center), stateMotion,
		s.When(speaking, s.Background(s.RGBA(139, 214, 193, .17)), s.Scale(1.06))).Children(func() {
		ui.Box().Style(s.Width(72), s.Height(72), s.Radius(36), s.BorderWidth(3), s.BorderColor(s.Transparent), s.Background(col),
			s.Align(s.Center), s.Justify(s.Center), stateMotion, s.When(speaking, s.BorderColor(mint))).Children(func() {
			ui.Text(func() string {
				initial, _ := utf8.DecodeRuneInString(peer.Get().Name)
				return strings.ToUpper(string(initial))
			}).Style(s.FontSize(29), s.FontWeight(s.Medium), s.TextColor(low))
		})
	})
}

func nameTag(p meeting.Participant, self, overlay bool) {
	label := p.Name
	if self {
		label += "（我）"
	}
	ui.Row().Style(s.When(overlay, s.Position(s.Absolute), s.Left(16), s.Bottom(15), s.Right(14)), s.When(!overlay, s.Justify(s.Center), s.MaxWidth(160)), s.Gap(7), s.When(p.Camera != nil, s.Background(s.RGBA(8, 13, 24, .78)), s.Radius(9), s.Padding(6, 8))).Children(func() {
		if p.Muted {
			ui.Icon(micOff).Style(s.FontSize(18), s.TextColor(danger))
		} else if p.Speaking {
			ui.Icon(mic).Style(s.FontSize(18), s.TextColor(mint))
		} else {
			icon(mic, 18)
		}
		ui.Text(label).Style(s.FontSize(15), s.FontWeight(s.Medium), s.SingleLine(true), s.TextColor(white))
	})
}
