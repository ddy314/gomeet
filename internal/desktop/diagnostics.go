package desktop

import (
	"fmt"
	"strings"

	"github.com/ddy314/gomeet/internal/meeting"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func latency(ms int) string {
	if ms <= 0 {
		return "—"
	}
	return fmt.Sprintf("%d ms", ms)
}

func linkLines(l meeting.LinkStats, sending bool) []string {
	sent, received := "—", "—"
	if sending || l.Remote {
		sent = fmt.Sprintf("%d 帧/秒 · %.2f Mbps　最慢发送 %d ms", l.SendFPS, float64(l.SendKbps)/1000, l.BlockMS)
	}
	if !sending || l.Remote {
		received = fmt.Sprintf("%d 帧/秒　最大帧间隔 %s", l.ReceiveFPS, latency(l.GapMS))
	}
	lines := []string{
		fmt.Sprintf("本机到中继 %s　对方到中继 %s　画面确认 %s", latency(l.RelayMS), latency(l.PeerRelayMS), latency(l.FrameRTT)),
		"编码　" + sent,
		"解码　" + received,
	}
	switch l.Protocol {
	case "TCP":
		lines = append(lines, "本机到中继 TCP · 无 QUIC 统计")
	case "QUIC":
		line := fmt.Sprintf("本机到中继 QUIC · 发送窗口 %.1f KiB", float64(l.WindowBytes)/1024)
		if l.HasInterval {
			line += fmt.Sprintf(" · 发出 %d 包 · 判丢 %d 包", l.SentPackets, l.LostPackets)
		}
		lines = append(lines, line)
	}
	return lines
}

// Build a short, in-memory history. No participant names, invite codes,
// network addresses, credentials or media are included in the copy.
func linkReport(st *meeting.State) string {
	var b strings.Builder
	for i, p := range st.Others {
		sending := st.Self.Screen != nil
		if !sending && p.Screen == nil {
			continue
		}
		role := "接收"
		if sending {
			role = "发送"
		}
		fmt.Fprintf(&b, "#%d 本机%s　%s\n", i+1, role, strings.Join(linkLines(p.Link, sending), "　"))
		if c := p.Link.Capture; sending && c.Mode != "" {
			fmt.Fprintf(&b, "  PipeWire %s · 输入 %d · 出队 %d · 限帧后 %d · 输入同序号 %d 帧/秒\n", c.Mode, c.Input, c.Queued, c.Selected, c.Repeated)
		}
		if l := p.Link; (sending || l.Remote) && l.TargetFPS > 0 {
			if !sending {
				b.WriteString("  对方发送端")
			}
			fmt.Fprintf(&b, "  共享降档等级 %d · 上限 %d 帧/秒 · 共享限速等待累计 %d ms · 写入累计 %d ms · 视频迟到 %d · 过期 %d · 共享刷新请求 %d\n",
				l.Level, l.TargetFPS, l.PaceMS, l.WriteMS, l.Late, l.Expired, l.Refresh)
		}
	}
	return b.String()
}

func (a *app) linkButton() {
	c := ui.Current()
	open := ui.NewSignal(false)
	var history []string
	ui.Effect(func() {
		now := a.now.Get()
		report := linkReport(a.state.Peek())
		if report != "" {
			if len(history) == 30 {
				history = history[1:]
			}
			history = append(history, now.Format("15:04:05")+" "+report)
		}
	})
	ui.Button("链路诊断").Style(textAction, feedback, s.Padding(0, 6), s.NoShrink(true)).OnClick(func() { open.Set(true) })
	ui.Dialog(open, func(panel ui.Element) {
		panel.Style(dialog, reveal, s.Width(572), s.Gap(14))
		ui.Text("共享链路诊断").Style(s.FontSize(22), s.FontWeight(s.Medium))
		ui.ScrollView().Style(s.MaxHeight(270)).Children(func() {
			ui.Dynamic(func() {
				state := a.state.Get()
				if linkReport(state) == "" {
					ui.Text("两人入会并开始共享屏幕后，这里会显示实时数据。").Style(s.TextColor(light))
					return
				}
				sending := state.Self.Screen != nil
				for _, p := range state.Others {
					if !sending && p.Screen == nil {
						continue
					}
					title := "接收自 " + p.Name
					if sending {
						title = "发送给 " + p.Name
					}
					ui.Column().Style(s.Padding(13), s.Background(tile), s.Radius(12), s.Gap(6), s.Margin(0, 0, 6, 0)).Children(func() {
						ui.Text(title).Style(s.SingleLine(true), s.FontWeight(s.Medium), s.TextColor(mint))
						for _, line := range linkLines(p.Link, sending) {
							ui.Text(line).Style(s.FontSize(14))
						}
						if !p.Link.Remote {
							ui.Text("等待对端数据，请确认双方均已更新。").Style(s.FontSize(13), s.TextColor(light))
						}
					})
				}
			})
		})
		ui.Text("中继数据为往返时间。画面确认从编码完成算到收到对端组帧回执，不含采集、解码和显示。判丢统计本机整条连接，含重传，可能跨采样周期。").Style(s.TextColor(light), s.FontSize(13))
		copied := ui.NewSignal("复制最近 30 条")
		ui.Row().Style(s.Gap(10), s.Justify(s.End)).Children(func() {
			ui.Button(copied.Get).Style(subtle, s.Height(40)).OnClick(func() {
				report := strings.Join(history, "")
				if report == "" {
					report = linkReport(a.state.Peek())
				}
				if report == "" {
					copied.Set("暂无共享数据")
					return
				}
				c.WriteClipboardThen(report, func(err error) {
					if err == nil {
						copied.Set("已复制")
					} else {
						copied.Set("复制失败")
					}
				})
			})
			ui.Button("关闭").Style(primary, s.Height(40)).OnClick(func() { open.Set(false) })
		})
	})
}
