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
	var reset func()
	copyCode := func() {
		c.WriteClipboardThen(invite.Code, func(err error) {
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
				brand(foreground)
				ui.Box().Style(s.Width(1), s.Height(20), s.Margin(0, 8), s.Background(line))
				ui.Show(func() bool { return len(a.state.Get().Others) > 0 || a.state.Get().Self.Camera != nil }, func() {
					ui.Text(invite.DisplayCode()).Style(s.FontSize(17), s.LetterSpacing(.6), s.FontWeight(s.Medium))
				})
				ui.Button("").Label("复制会议号").Style(textAction, s.Width(120), s.Padding(0, 6)).OnClick(copyCode).Children(func() {
					ui.Show(func() bool { return copied.Get() == "已复制" }, func() { icon(check, 18) }, func() { icon(copyIcon, 18) })
					ui.Text(func() string {
						if copied.Get() != "" {
							return copied.Get()
						}
						return "复制会议号"
					})
				})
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
			ui.Row().Style(s.Height(88), s.Gap(10), s.Justify(s.Center)).Children(func() {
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
					ui.Button("").Label(micLabel).Tooltip("切换麦克风  Ctrl+M").OnClick(toggle).
						Style(control, s.Width(127), s.Padding(0, 4, 0, 10), s.Radius(24, 6, 6, 24), s.When(muted, s.TextColor(danger), s.Background(dangerContainer), s.Hover(s.Background(s.Hex("#814442"))))).Children(func() {
						ui.Show(muted, func() { icon(micOff, 20) }, func() { icon(mic, 20) })
						ui.Text(micLabel)
					})
					a.deviceMenu(control)
				})
				a.videoControls(shareOpen)
				a.volumeButton()
				ui.Box().Style(s.Width(1), s.Height(24), s.Margin(0, 6), s.Background(line))
				action("离开会议", hangup, s.Of(leaveStyle, s.Padding(0, 16)), exit)
			})
		})
	})
	ui.Dialog(confirm, func(panel ui.Element) {
		panel.Style(dialog, s.Width(360))
		ui.Text("离开会议？").Style(s.FontSize(24), s.FontWeight(s.Regular))
		ui.Row().Style(s.Gap(12), s.Justify(s.End)).Children(func() {
			ui.Button("取消").Style(ghost, s.Height(40)).OnClick(func() { confirm.Set(false) })
			ui.Button("确认离开").Style(leaveStyle, s.Height(40)).OnClick(a.leave)
		})
	})
}

func waiting(state *meeting.State) {
	ui.Column().Style(s.Grow(1), s.MinHeight(0), s.Background(tile), s.Radius(24), s.Gap(12), s.Padding(24),
		s.Align(s.Center), s.Justify(s.Center)).Children(func() {
		avatar(state.Self, 0)
		ui.Text("会议号").Style(s.FontSize(15), s.TextColor(light))
		ui.Text(state.Invite.DisplayCode()).Style(s.FontSize(40), s.LetterSpacing(1.5), s.FontWeight(s.Medium), s.TextColor(highlight))
		ui.Text("等待朋友加入").Style(s.FontSize(16), s.TextColor(light))
		nameTag(state.Self, true)
	})
}

func participant(peer *ui.Store[meeting.Participant], index int) {
	ui.Box().Style(s.MinHeight(0), s.MinWidth(0), s.Radius(20), s.Background(tile), s.BorderWidth(2), s.BorderColor(s.Transparent),
		s.When(func() bool { return peer.Get().Speaking }, s.BorderColor(mint)), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
		ui.DynamicOn(func() *meeting.Picture { return peer.Get().Camera }, func(pic *meeting.Picture) {
			if pic != nil {
				newPlayer(pic).show(ui.Cover)
			} else {
				ui.Dynamic(func() { avatar(peer.Get(), index) })
			}
		})
		ui.Dynamic(func() {
			member := peer.Get()
			nameTag(member, index == 0)
			if member.Status != "" && member.Status != meeting.Connected {
				ui.Text(member.Status).Style(s.Position(s.Absolute), s.Right(14), s.Top(12), s.TextColor(s.Hex("#ffcf91")), s.FontSize(13))
			}
		})
	})
}

func avatar(member meeting.Participant, index int) {
	initial, _ := utf8.DecodeRuneInString(member.Name)
	col := avatarColors[index%len(avatarColors)]
	ring := s.Transparent
	if member.Speaking {
		ring = mint
	}
	ui.Box().Style(s.Width(96), s.Height(96), s.Radius(48), s.BorderWidth(4), s.BorderColor(ring),
		s.Background(col), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
		ui.Text(strings.ToUpper(string(initial))).Style(s.FontSize(38), s.FontWeight(s.Medium), s.TextColor(low))
	})
}

func nameTag(p meeting.Participant, self bool) {
	label := p.Name
	if self {
		label += "（我）"
	}
	ui.Row().Style(s.Position(s.Absolute), s.Left(16), s.Bottom(15), s.Right(14), s.Gap(8), s.When(p.Camera != nil, s.Background(s.RGBA(8, 13, 24, .78)), s.Radius(9), s.Padding(6, 8))).Children(func() {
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
