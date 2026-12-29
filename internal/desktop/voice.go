package desktop

import (
	"context"
	"fmt"

	"github.com/ddy314/gomeet/internal/meeting"
	"github.com/ddy314/gomeet/internal/voice"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

var (
	waveform    = symbol(`<path d="M2 10v4M6 6v12M10 2v20M14 7v10M18 4v16M22 9v6"/>`)
	lock        = symbol(`<rect x="4" y="10" width="16" height="12" rx="3"/><path d="M7 10V7a5 5 0 0 1 10 0v3M12 15v2"/>`)
	voiceButton = s.Of(s.Height(34), s.Padding(0, 12), s.Radius(8), s.FontSize(14))
)

type voiceDraft struct {
	profile                             *ui.Signal[*voice.Profile]
	noise, enabled, gpu, ssm, recording *ui.Signal[bool]
}

func newVoiceDraft(p preferences) voiceDraft {
	d := voiceDraft{
		profile: ui.NewSignal(p.Voice), enabled: ui.NewSignal(p.VoiceEnabled),
		noise: ui.NewSignal(!p.NoiseDisabled), gpu: ui.NewSignal(p.VoiceGPU),
		ssm: ui.NewSignal(p.VoiceSSM), recording: ui.NewSignal(false),
	}
	// Keep personal enhancement and denoising in sync across tabs.
	ui.Effect(func() {
		if d.enabled.Get() {
			d.noise.Set(true)
		}
	})
	ui.Effect(func() {
		if !d.noise.Get() {
			d.enabled.Set(false)
		}
	})
	return d
}

func (a *app) voiceSection(d voiceDraft, input *ui.Signal[string]) {
	view := ui.Current()
	progress := ui.NewSignal(meeting.EnrollProgress{})
	message := ui.NewSignal("")
	var cancel context.CancelFunc
	var finish chan struct{}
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
		finish = make(chan struct{})
		progress.Set(meeting.EnrollProgress{})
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
		go func(device string, finish <-chan struct{}) {
			profile, err := a.enrollVoice(ctx, device, finish, func(p meeting.EnrollProgress) {
				post(func() { progress.Set(p) })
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
		}(input.Peek(), finish)
	}
	remove := func() {
		message.Set("")
		d.profile.Set(nil)
		d.enabled.Set(false)
	}

	ui.Column().Style(s.Gap(9)).Children(func() {
		ui.Row().Style(s.Gap(10), s.Height(30)).Children(func() {
			ui.Text(voiceTab).Style(s.FontSize(21), s.FontWeight(s.Bold))
			ui.Text("实验性").Style(s.FontSize(12), s.TextColor(highlight), s.Background(s.Hex("#293f61")), s.Radius(6), s.Padding(3, 7))
			ui.Show(func() bool { return !a.inCall.Get() }, func() {
				ui.Spacer()
				ui.Text("使用「音频」中选择的麦克风").Style(s.TextColor(light), s.FontSize(13))
			})
		})
		ui.Column().Style(s.Background(s.Hex("#182130")), s.Padding(8, 16), s.Radius(12), s.Gap(4)).Children(func() {
			ui.Dynamic(func() {
				if d.recording.Get() {
					voiceProgress(progress, finish, stop)
					return
				}
				profile := d.profile.Get()
				ready := profile != nil
				inCall := a.inCall.Get() || a.busy.Get()
				deleting := !ready && a.audio.Peek().Voice != nil
				ui.Row().Style(s.Gap(9), s.Height(34)).Children(func() {
					if ready {
						ui.Icon(check).Style(s.Width(20), s.Height(20), s.TextColor(mint))
						ui.Text("已录制声音特征").Style(s.FontWeight(s.Semibold))
						ui.Spacer()
						if !inCall {
							ui.Button("重新录制").Style(subtle, voiceButton).OnClick(start)
						}
						ui.Button("删除").Style(ghost, voiceButton, s.TextColor(danger)).OnClick(remove)
					} else {
						ui.Icon(waveform).Style(s.Width(20), s.Height(20), s.TextColor(highlight))
						if deleting {
							ui.Text("保存后将删除声音特征").Style(s.FontWeight(s.Semibold), s.TextColor(danger))
						} else if inCall || message.Get() != "" {
							ui.Text("尚未录制声音特征").Style(s.FontWeight(s.Semibold))
						} else {
							ui.Text(fmt.Sprintf("录满 %d 秒有效语音自动完成", meeting.EnrollTarget)).Style(s.FontWeight(s.Semibold))
						}
						ui.Spacer()
						if !inCall {
							action("开始录制", mic, s.Of(primary, voiceButton), start)
						}
					}
				})
				ui.Column().Style(s.Height(47), s.Justify(s.Center), s.Gap(3)).Children(func() {
					switch {
					case message.Get() != "":
						ui.Text(message).Style(s.TextColor(danger), s.FontSize(14))
					case inCall:
						ui.Text("请先离开会议，再录制声音。").Style(s.TextColor(light))
					case ready && profile.Version == 1:
						ui.Text("旧版声音特征仍可使用。重新录制可采集更多语音变化。").Style(s.FontSize(14), s.TextColor(light))
					case ready:
						ui.Text("点击「保存」应用更改。重新录制会替换原有的声音特征。").Style(s.FontSize(14), s.TextColor(light))
					default:
						ui.Text("在安静处自然说话或跟着提示朗读，试试不同的语速。")
						ui.Text(fmt.Sprintf("说满 %d 秒可提前完成，录制最长 3 分钟。", meeting.EnrollMinimum))
					}
				})
				ui.Row().Style(s.Gap(6), s.TextColor(light), s.FontSize(13)).Children(func() {
					icon(lock, 14)
					ui.Text("声音特征仅保存在本机设置中，不保存录音。")
				})
			})
		})
		option := s.Of(s.Height(44), s.Disabled(s.Opacity(.78)))
		preference("个人语音增强", "开启后自动降噪并突出你的声音，关闭后保留通用降噪。", d.enabled).
			Style(option).Disabled(func() bool { return d.profile.Get() == nil || d.recording.Get() })
		preference("SSM 流式增强（实验性）", "降噪时参考此前的语音，实时调整各频段的音量和相位。", d.ssm).
			Style(option).Disabled(d.recording)
		preference("GPU 加速", "加速通用降噪和个人增强，OpenCL 不可用时自动使用 CPU。", d.gpu).
			Style(option).Disabled(d.recording)
	})
}

// Rotate on speech time, so pausing to read does not skip a prompt.
var readingPrompts = [][2]string{
	{"早上好，窗外的阳光刚好照进房间。", "今天我们先聊聊上周的进展，再一起安排接下来的工作。"},
	{"你平时喜欢走路，还是骑车？我常沿着河边慢慢走。", "有时候天色还早，能看见几只小鸟从桥下飞过去。"},
	{"这个周末，我想去附近的市场买些新鲜蔬菜。", "要是碰见熟悉的朋友，我们就坐下来喝杯茶，聊聊天。"},
	{"下午两点半有一场讨论会，大家都能参加吗？", "我会提前发出资料，有问题的话，我们可以一起看看。"},
	{"雨停了，街边的树叶上还挂着几颗水珠。", "远处传来一阵清脆的车铃声，面包店也亮起了暖黄的灯。"},
	{"最近我开始学做几道家常菜，切菜的速度也快了不少。", "等下次朋友来做客，我打算请他们尝尝我的手艺。"},
}

func voiceProgress(progress *ui.Signal[meeting.EnrollProgress], finish chan<- struct{}, stop func()) {
	finishing := ui.NewSignal(false)
	ui.Row().Style(s.Gap(9), s.Height(34)).Children(func() {
		ui.Box().Style(s.Width(9), s.Height(9), s.Radius(5), s.Background(danger))
		ui.Text(func() string {
			return fmt.Sprintf("有效语音  %d / %d 秒", progress.Get().Seconds, meeting.EnrollTarget)
		}).Style(s.FontWeight(s.Semibold))
		ui.Spacer()
		ui.Button("完成录制").Style(primary, voiceButton).Disabled(func() bool {
			return finishing.Get() || progress.Get().Seconds < meeting.EnrollMinimum
		}).OnClick(func() {
			if finishing.Peek() {
				return
			}
			finishing.Set(true)
			close(finish)
		})
		ui.Button("取消录制").Style(ghost, voiceButton, s.TextColor(danger)).OnClick(stop)
	})
	// Give a manually selected passage its full reading time too.
	type passage struct{ index, start int }
	selected := ui.NewSignal(passage{})
	current := func() int {
		p := selected.Get()
		elapsed := min(progress.Get().Seconds, meeting.EnrollTarget-1) - p.start
		return (p.index + elapsed*len(readingPrompts)/meeting.EnrollTarget) % len(readingPrompts)
	}
	ui.Column().Style(s.Height(47), s.Justify(s.Center), s.Gap(3)).Children(func() {
		for line := range 2 {
			ui.Text(func() string { return readingPrompts[current()][line] }).Style(s.FontSize(16))
		}
	})
	ui.Row().Style(s.Gap(10), s.TextColor(light), s.FontSize(13)).Children(func() {
		ui.Text(func() string {
			if finishing.Get() || progress.Get().Seconds >= meeting.EnrollTarget {
				return "正在处理"
			}
			if progress.Get().Speaking {
				return "正在说话"
			}
			return "等待说话"
		}).Style(s.TextColor(highlight))
		ui.ProgressBar(func() float64 {
			return float64(progress.Get().Seconds) / meeting.EnrollTarget
		}).Style(s.Grow(1), s.TextColor(mint))
		ui.Text("也可以自由说话")
		ui.Button("换一段").Style(subtle, s.Height(26), s.Padding(0, 9), s.Radius(7), s.FontSize(13)).OnClick(func() {
			selected.Set(passage{current() + 1, progress.Peek().Seconds})
		})
	})
}
