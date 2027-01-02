package desktop

import (
	"strings"
	"testing"
	"time"

	"github.com/ddy314/gomeet/internal/meeting"
	"github.com/egoist/mygo/ui"
)

func TestLinkDialog(t *testing.T) {
	a := newApp(preferences{Name: "本地测试"}, "")
	st := meeting.State{Self: meeting.Participant{Member: meeting.Member{ID: "local", Name: "测试本人"}, Screen: meeting.NewPicture(nil)}, Invite: meeting.Invite{Code: "123456789"}, Others: []meeting.Participant{{Member: meeting.Member{ID: "sample", Name: "远端测试"}, Status: meeting.Connected, Link: meeting.LinkStats{TargetFPS: 30, PaceMS: 213, RelayMS: 42, PeerRelayMS: 19, FrameRTT: 86, SendFPS: 60, ReceiveFPS: 58, SendKbps: 5420, BlockMS: 28, GapMS: 57, Remote: true}}}}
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
	for _, v := range []string{"测试", "123456789", "sample", "local"} {
		if strings.Contains(s, v) {
			t.Fatal("identifier in report")
		}
	}
	if !strings.Contains(s, "限速等待累计 213 ms") || !strings.Contains(s, "86 ms") || !strings.Contains(s, "58 帧/秒") {
		t.Fatal(s)
	}
	click(t, tt, "关闭")
	if tt.HasText("共享链路诊断") {
		t.Fatal("dialog still open")
	}
}
