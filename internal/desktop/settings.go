package desktop

import (
	"fmt"

	"github.com/ddy314/gomeet/internal/meeting"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	generalTab = "常规"
	audioTab   = "音频"
	voiceTab   = "我的声音"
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
	out, in := ui.NewSignal(p.Speaker), ui.NewSignal(p.Microphone)
	output := ui.NewSignal(float64(p.Levels.Output.Percent()))
	input := ui.NewSignal(float64(p.Levels.Input.Percent()))
	if session := a.session; session != nil {
		// Preview changes without restarting either device or opening a muted mic.
		ui.Effect(func() {
			session.SetLevels(meeting.Levels{Input: meeting.AtPercent(int(input.Get())), Output: meeting.AtPercent(int(output.Get()))})
		})
		ui.OnCleanup(func() { session.SetLevels(a.levels) })
	}
	voice := newVoiceDraft(p)
	muted := ui.NewSignal(!p.General.StartUnmuted)
	timer := ui.NewSignal(!p.General.HideTimer)
	confirm := ui.NewSignal(p.General.ConfirmLeave)
	save := func() {
		p.Speaker, p.Microphone = out.Peek(), in.Peek()
		p.NoiseDisabled = !voice.noise.Peek()
		p.Voice, p.VoiceEnabled = voice.profile.Peek(), voice.enabled.Peek()
		p.VoiceGPU, p.VoiceSSM = voice.gpu.Peek(), voice.ssm.Peek()
		p.Levels = meeting.Levels{Input: meeting.AtPercent(int(input.Peek())), Output: meeting.AtPercent(int(output.Peek()))}
		p.General = generalOptions{StartUnmuted: !muted.Peek(), HideTimer: !timer.Peek(), ConfirmLeave: confirm.Peek()}
		if err := a.save(p); err != nil {
			msg.Set("无法保存设置，请检查配置目录权限")
			return
		}
		if a.general.Peek().StartUnmuted != p.General.StartUnmuted && !a.inCall.Peek() {
			a.micOn.Set(p.General.StartUnmuted && !a.audio.Peek().Disabled)
		}
		a.levels = p.Levels
		a.general.Set(p.General)
		a.applyAudio(p.audio(a.audio.Peek().Disabled))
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
		}{{generalTab, gear}, {audioTab, mic}, {voiceTab, waveform}} {
			ui.Button("").Label(item.title).OnClick(func() { tab.Set(item.title) }).Style(ghost, s.Justify(s.Start), s.Gap(12), s.Height(44), s.Radius(10),
				s.FontSize(15), s.FontWeight(s.Medium), s.When(func() bool { return tab.Get() == item.title }, s.Background(s.Hex("#24395c")), s.TextColor(highlight))).
				Children(func() { icon(item.glyph, 18); ui.Text(item.title) })
		}
	})
	ui.Box().Style(s.Width(1), s.Background(line))
	ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Padding(27, 28, 22, 28), s.Gap(14),
		s.When(func() bool { return tab.Get() == voiceTab }, s.Gap(9))).Children(func() {
		ui.Dynamic(func() {
			switch tab.Get() {
			case generalTab:
				settingsTitle("常规设置")
				preference("入会时静音", "每次入会前都可以单独调整麦克风状态。", muted)
				preference("显示会议时长", "在会议窗口右上角显示通话计时。", timer)
				preference("离开会议前确认", "点击离开会议时先询问，避免误触。", confirm)
			case audioTab:
				a.audioSection(out, in, output, input, voice)
			case voiceTab:
				a.voiceSection(voice, in)
			}
		})
		ui.Spacer()
		ui.Box().Style(s.Height(1), s.Background(line))
		ui.Row().Style(s.Gap(10)).Children(func() {
			ui.Text(msg).Style(s.FontSize(13), s.TextColor(danger), s.Grow(1))
			ui.Button("取消").Style(ghost, s.Height(40), s.FontSize(14)).OnClick(func() { a.settings.Set("") })
			ui.Button("保存").Style(primary, s.Height(40), s.FontSize(14), s.Width(86)).Disabled(voice.recording).OnClick(save)
		})
	})
}

func settingsTitle(title string) {
	ui.Text(title).Style(s.FontSize(21), s.FontWeight(s.Bold), s.Margin(0, 0, 9, 0))
}

func preference(title, help string, value *ui.Signal[bool]) ui.Element {
	return ui.Row().Style(s.Height(66), s.Gap(12)).Children(func() {
		ui.Column().Style(s.Grow(1), s.Gap(5)).Children(func() {
			ui.Text(title).Style(s.FontWeight(s.Semibold))
			ui.Text(help).Style(s.FontSize(14), s.TextColor(light))
		})
		ui.Switch(value, "").Label(title)
	})
}

func (a *app) audioSection(out, in *ui.Signal[string], output, input *ui.Signal[float64], voice voiceDraft) {
	refresh := ui.NewSignal(0)
	ui.Row().Style(s.Height(34)).Children(func() {
		ui.Text("音频设置").Style(s.FontSize(21), s.FontWeight(s.Bold))
		ui.Spacer()
		ui.Button("重置音量").Style(ghost, s.FontSize(14), s.Height(34), s.Padding(0, 10), s.TextColor(highlight)).OnClick(func() { output.Set(100); input.Set(100) })
		ui.Button("刷新设备").Style(ghost, s.FontSize(14), s.Height(34), s.Padding(0, 10), s.TextColor(highlight)).OnClick(func() { refresh.Set(refresh.Peek() + 1) })
	})
	ui.Dynamic(func() {
		refresh.Get()
		a.withDevices(func(list meeting.Devices) {
			deviceVolume("扬声器", "输出音量", out, list.Speakers, output)
			deviceVolume("麦克风", "输入音量", in, list.Microphones, input)
		})
	})
	ui.Row().Style(s.Gap(10), s.Height(28)).Children(func() {
		ui.Text("麦克风降噪").Style(s.FontWeight(s.Medium))
		ui.Text(func() string {
			if voice.enabled.Get() {
				return "关闭降噪会同时关闭个人语音增强"
			}
			if voice.noise.Get() {
				return "通用降噪 · 在「我的声音」中开启个人语音增强"
			}
			return "开启后使用通用降噪"
		}).Style(s.TextColor(light), s.FontSize(13))
		ui.Spacer()
		ui.Switch(voice.noise, "").Label("麦克风降噪")
	})
}

func deviceVolume(title, label string, device *ui.Signal[string], list []meeting.Device, level *ui.Signal[float64]) {
	ui.Column().Style(s.Gap(7)).Children(func() {
		deviceSelect(title, device, list)
		ui.Row().Style(s.Gap(14), s.Height(25)).Children(func() {
			ui.Text(label).Style(s.FontSize(14), s.TextColor(light))
			ui.StepSlider(level, 0, 200, 1).Label("调节" + label).Style(s.Grow(1))
			ui.Text(func() string { return fmt.Sprintf("%.0f%%", level.Get()) }).Style(s.Width(47), s.FontWeight(s.Medium), s.TextAlign(s.End), s.TextColor(highlight))
		})
	})
}
