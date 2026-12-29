package desktop

import (
	"fmt"

	"github.com/ddy314/gomeet/internal/meeting"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// Only the receive buses belong here. The microphone stays in Audio.
type playbackDraft struct {
	master, voices, shared *ui.Signal[float64]
}

func newPlayback(l meeting.Levels) playbackDraft {
	return playbackDraft{ui.NewSignal(float64(l.Output.Percent())), ui.NewSignal(float64(l.Voices.Percent())), ui.NewSignal(float64(l.Shared.Percent()))}
}

func (d playbackDraft) read(input int) meeting.Levels {
	return meeting.Levels{Input: meeting.AtPercent(input), Output: meeting.AtPercent(int(d.master.Get())), Voices: meeting.AtPercent(int(d.voices.Get())), Shared: meeting.AtPercent(int(d.shared.Get()))}
}

func (d playbackDraft) resetBalance() {
	d.voices.Set(100)
	d.shared.Set(100)
}

func volumeRow(glyph *ui.SVG, label string, v *ui.Signal[float64]) {
	ui.Row().Style(s.Height(36), s.Gap(12), s.TextColor(light)).Children(func() {
		icon(glyph, 18)
		ui.Text(label).Style(s.Width(64), s.FontSize(14), s.TextColor(foreground))
		// Retain the native slider's semantics, hit testing and keyboard
		// controls. Its thumb center is inset by 10 px at either end.
		ui.StepSlider(v, 0, 200, 1).Label("调节"+label).Style(s.Grow(1), s.Height(36), s.Radius(10)).Draw(func(p *ui.Painter, r ui.Rect) {
			x := r.X + 10 + (r.W-20)*float32(v.Peek()/200)
			y := r.Y + r.H/2
			const gap = 6
			p.Fill(ui.Rect{X: r.X, Y: y - 5, W: x - r.X - gap, H: 10}, highlight, 5)
			p.Fill(ui.Rect{X: x + gap, Y: y - 5, W: r.X + r.W - x - gap, H: 10}, secondaryContainer, 5)
			// Mark unity, including when the thumb is above 100%.
			mid := r.X + r.W/2
			if x < mid-10 {
				p.Fill(ui.Rect{X: mid - 2, Y: y - 2, W: 4, H: 4}, onSecondaryContainer, 2)
			} else if x > mid+10 {
				p.Fill(ui.Rect{X: mid - 2, Y: y - 2, W: 4, H: 4}, onPrimary, 2)
			}
			p.Fill(ui.Rect{X: x - 2, Y: y - 14, W: 4, H: 28}, highlight, 2)
		})
		ui.Text(func() string { return fmt.Sprintf("%.0f%%", v.Get()) }).Style(s.Width(44), s.FontSize(14), s.TextColor(highlight), s.FontWeight(s.Medium), s.TextAlign(s.End))
	})
}

func (d playbackDraft) balance() {
	volumeRow(users, "会议人声", d.voices)
	volumeRow(screenIcon, "共享声音", d.shared)
}

// The call popover applies changes as the knob moves. Persist on dismissal
// instead of blocking input on a settings file write for each pixel.
func (a *app) volumeButton() {
	open := ui.NewSignal(false)
	anchor := action("音量", volumeIcon, s.Of(control, s.Width(96), s.Padding(0, 12), s.When(open, s.Background(secondaryContainer), s.TextColor(onSecondaryContainer))), func() { open.Set(!open.Peek()) }).Tooltip("调节会议人声和共享声音")
	ui.Popover(anchor, open, func(panel ui.Element) {
		initial := a.levels
		d := newPlayback(initial)
		panel.Style(s.Width(392), s.Padding(16, 20, 20, 20), s.Gap(4), s.Background(surface), s.Radius(20), s.BorderWidth(0), s.TextColor(foreground))
		ui.Row().Style(s.Height(40)).Children(func() {
			ui.Text("播放音量").Style(s.FontSize(18), s.FontWeight(s.Medium))
			ui.Spacer()
			ui.Button("重置音量").Style(textAction, s.Padding(0, 8)).OnClick(d.resetBalance)
		})
		d.balance()
		hint := "仅调节你听到的声音"
		if initial.Output.Percent() == 0 {
			hint = "输出音量为 0%，请在音频设置中调高总音量"
		} else if a.audio.Peek().Disabled {
			hint = "电脑音频已停用，请先在麦克风菜单中启用"
		}
		ui.Text(hint).Style(s.Margin(6, 0, 0, 0), s.FontSize(13), s.TextColor(light))
		ui.Effect(func() {
			next := d.read(initial.Input.Percent())
			if next != a.levels {
				a.levels = next
				if a.session != nil {
					a.session.SetLevels(next)
				}
			}
		})
		ui.OnCleanup(func() {
			if a.levels != initial {
				if err := a.save(a.preferences()); err != nil {
					a.audioError.Set("音量已调节，但未能保存")
				}
			}
		})
	}, ui.Placement{Side: ui.SideTop, Align: s.Center, Offset: 12, EdgeMargin: 16, SwallowOutside: true})
}
