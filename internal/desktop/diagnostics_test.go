package desktop

import (
	"strings"
	"testing"
	"time"

	"github.com/ddy314/gomeet/internal/meeting"
	"github.com/ddy314/gomeet/internal/vcodec"
	"github.com/egoist/mygo/ui"
)

func TestLinkDialog(t *testing.T) {
	a := newApp(preferences{Name: "本地测试"}, "")
	st := meeting.State{Self: meeting.Participant{Member: meeting.Member{ID: "local", Name: "测试本人"}, Screen: meeting.NewPicture(nil)}, Invite: meeting.Invite{Code: "123456789"}, Others: []meeting.Participant{{Member: meeting.Member{ID: "sample", Name: "远端测试"}, Status: meeting.Connected, Link: meeting.LinkStats{TargetFPS: 30, PaceMS: 213, RelayMS: 42, PeerRelayMS: 19, FrameRTT: 86, SendFPS: 60, ReceiveFPS: 58, SendKbps: 5420, BlockMS: 28, GapMS: 57, Remote: true}}}}
	st.Others[0].Link.Capture = vcodec.CaptureRates{Mode: "cuda", Input: 147, Queued: 119, Selected: 60, Repeated: 5}
	l := &st.Others[0].Link
	l.Protocol, l.WindowBytes, l.HasInterval, l.SentPackets, l.LostPackets = "QUIC", 4096, true, 88, 17
	a.state.Set(&st)
	a.inCall.Set(true)
	a.started = time.Now()
	a.now.Set(a.started)
	tt := ui.NewTester(a.view, 800, 560)
	tt.Advance(time.Second)
	shot(t, tt, "sharing")
	click(t, tt, "链路诊断")
	shot(t, tt, "links")
	if !tt.HasText("共享链路诊断") || !tt.HasText("发送给 远端测试") {
		t.Fatal(tt.Texts())
	}
	s := linkReport(&st)
	if !strings.Contains(s, "本机到中继 QUIC · 发送窗口 4.0 KiB · 发出 88 包 · 判丢 17 包") {
		t.Fatal(s)
	}
	for _, v := range []string{"测试", "123456789", "sample", "local"} {
		if strings.Contains(s, v) {
			t.Fatal("identifier in report")
		}
	}
	if !strings.Contains(s, "输入 147 · 出队 119 · 限帧后 60 · 输入同序号 5") || !strings.Contains(s, "限速等待累计 213 ms") || !strings.Contains(s, "86 ms") || !strings.Contains(s, "58 帧/秒") {
		t.Fatal(s)
	}
	click(t, tt, "关闭")
	if tt.HasText("共享链路诊断") {
		t.Fatal("dialog still open")
	}
}

func TestViewerLinkDetails(t *testing.T) {
	st := meeting.State{Others: []meeting.Participant{{
		Screen: meeting.NewPicture(nil),
		Link:   meeting.LinkStats{TargetFPS: 6, Level: 3, PaceMS: 571, WriteMS: 6, Remote: true},
	}}}
	if s := linkReport(&st); !strings.Contains(s, "对方发送端") || !strings.Contains(s, "等待累计 571 ms · 写入累计 6 ms") {
		t.Fatal(s)
	}
	st.Others[0].Link.TargetFPS = 0
	if s := linkReport(&st); strings.Contains(s, "对方发送端") {
		t.Fatal("legacy report invented sender details", s)
	}
}
