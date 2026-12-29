package desktop

import (
	"context"
	"fmt"

	"github.com/ddy314/gomeet/internal/voice"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

var (
	waveform = symbol(`<path d="M2 10v4M6 6v12M10 2v20M14 7v10M18 4v16M22 9v6"/>`)
	lock     = symbol(`<rect x="4" y="10" width="16" height="12" rx="3"/><path d="M7 10V7a5 5 0 0 1 10 0v3M12 15v2"/>`)
)

type voiceDraft struct {
	profile                 *ui.Signal[*voice.Profile]
	enabled, gpu, recording *ui.Signal[bool]
}

func newVoiceDraft(p preferences) voiceDraft {
	return voiceDraft{
		profile: ui.NewSignal(p.Voice), enabled: ui.NewSignal(p.VoiceEnabled),
		gpu: ui.NewSignal(p.VoiceGPU), recording: ui.NewSignal(false),
	}
}

func (a *app) voiceSection(d voiceDraft, input *ui.Signal[string]) {
	view := ui.Current()
	progress := ui.NewSignal(0)
	message := ui.NewSignal("")
	var cancel context.CancelFunc
	stop := func() {
		if cancel != nil {
			cancel()
			cancel = nil
			d.recording.Set(false)
		}
	}
	// The draft survives tab changes. Access to the microphone does not.
	ui.OnCleanup(stop)
	ui.Effect(func() {
		if a.busy.Get() || a.inCall.Get() {
			stop()
		}
	})
	start := func() {
		if cancel != nil || a.session != nil || a.busy.Peek() || a.inCall.Peek() {
			return
		}
		ctx, done := context.WithCancel(context.Background())
		cancel = done
		progress.Set(0)
		message.Set("")
		d.recording.Set(true)
		// A canceled attempt may still have progress or a result queued
		// when the next recording starts, even on the same page.
		post := func(fn func()) {
			if ctx.Err() == nil {
				view.Post(func() {
					if ctx.Err() == nil {
						fn()
					}
				})
			}
		}
		go func(device string) {
			profile, err := a.enrollVoice(ctx, device, func(percent int) {
				post(func() { progress.Set(percent) })
			})
			post(func() {
				stop()
				if err != nil {
					message.Set(err.Error())
				} else if !profile.Valid() {
					message.Set("未能提取声音特征，请重新录制")
				} else {
					d.profile.Set(profile)
					d.enabled.Set(true)
				}
			})
		}(input.Peek())
	}
	remove := func() {
		message.Set("")
		d.profile.Set(nil)
		d.enabled.Set(false)
		d.gpu.Set(false)
	}

	ui.Column().Style(s.Gap(12)).Children(func() {
		ui.Row().Style(s.Gap(10), s.Height(30)).Children(func() {
			ui.Text(voiceTab).Style(s.FontSize(21), s.FontWeight(s.Bold))
			ui.Text("实验性").Style(s.FontSize(12), s.TextColor(highlight), s.Background(s.Hex("#293f61")), s.Radius(6), s.Padding(3, 7))
			ui.Show(func() bool { return !a.inCall.Get() }, func() {
				ui.Spacer()
				ui.Text("使用「音频」中选择的麦克风").Style(s.TextColor(light), s.FontSize(13))
			})
		})
		ui.Column().Style(s.Background(s.Hex("#182130")), s.Padding(13, 16), s.Radius(12), s.Gap(9)).Children(func() {
			ui.Dynamic(func() {
				ready := d.profile.Get() != nil
				recording := d.recording.Get()
				inCall := a.inCall.Get() || a.busy.Get()
				deleting := !ready && !recording && a.audio.Peek().Voice != nil
				ui.Row().Style(s.Gap(9), s.Height(34)).Children(func() {
					buttonStyle := s.Of(s.Height(34), s.Padding(0, 12), s.Radius(8), s.FontSize(14))
					switch {
					case recording:
						ui.Box().Style(s.Width(9), s.Height(9), s.Radius(5), s.Background(danger))
						ui.Text(func() string { return fmt.Sprintf("录制中，请朗读  %d%%", progress.Get()) }).Style(s.FontWeight(s.Semibold))
						ui.ProgressBar(func() float64 { return float64(progress.Get()) / 100 }).Style(s.Grow(1), s.TextColor(highlight), s.Margin(0, 8))
						ui.Button("取消录制").Style(ghost, buttonStyle, s.TextColor(danger)).OnClick(stop)
					case ready:
						ui.Icon(check).Style(s.Width(20), s.Height(20), s.TextColor(mint))
						ui.Text("已录制声音特征").Style(s.FontWeight(s.Semibold))
						ui.Spacer()
						if !inCall {
							ui.Button("重新录制").Style(subtle, buttonStyle).OnClick(start)
						}
						ui.Button("删除").Style(ghost, buttonStyle, s.TextColor(danger)).OnClick(remove)
					default:
						ui.Icon(waveform).Style(s.Width(20), s.Height(20), s.TextColor(highlight))
						if deleting {
							ui.Text("保存后将删除声音特征").Style(s.FontWeight(s.Semibold), s.TextColor(danger))
						} else if inCall || message.Get() != "" {
							ui.Text("尚未录制声音特征").Style(s.FontWeight(s.Semibold))
						} else {
							ui.Text("开始录制后，请自然朗读约 8 秒").Style(s.FontWeight(s.Semibold))
						}
						ui.Spacer()
						if !inCall {
							action("开始录制", mic, s.Of(primary, buttonStyle), start)
						}
					}
				})
				ui.Column().Style(s.Height(47), s.Justify(s.Center), s.Gap(3)).Children(func() {
					switch {
					case message.Get() != "":
						ui.Text(message).Style(s.TextColor(danger), s.FontSize(14))
					case inCall:
						ui.Text("请先离开会议，再录制声音。").Style(s.TextColor(light))
					case ready && !recording:
						ui.Text("点击「保存」应用更改。重新录制会替换原有的声音特征。").Style(s.FontSize(14), s.TextColor(light))
					default:
						ui.Text("早上好，窗外的阳光刚好照进房间。").Style(s.FontSize(16))
						ui.Text("今天我们先聊聊上周的进展，再一起安排接下来的工作。").Style(s.FontSize(16))
					}
				})
				ui.Row().Style(s.Gap(6), s.TextColor(light), s.FontSize(13)).Children(func() {
					icon(lock, 14)
					ui.Text("声音特征仅保存在本机设置中，不保存录音。")
				})
			})
		})
		option := s.Of(s.Height(50), s.Disabled(s.Opacity(.78)))
		preference("个人语音增强", "突出你的声音，尝试减弱周围其他人的说话声。", d.enabled).
			Style(option).Disabled(func() bool { return d.profile.Get() == nil || d.recording.Get() })
		preference("GPU 加速", "使用 OpenCL 加速处理，不可用时自动切换到 CPU。", d.gpu).
			Style(option).Disabled(func() bool { return !d.enabled.Get() || d.recording.Get() })
	})
}
