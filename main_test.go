package main

import (
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ddy314/gomeet/internal/meeting"
	"github.com/egoist/mygo/ui"
)

func shot(t *testing.T, tt *ui.Tester, name string) {
	t.Helper()
	dir := os.Getenv("GOMEET_RENDER_DIR")
	if dir == "" {
		return
	}
	f, err := os.Create(filepath.Join(dir, name+".png"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, tt.Image()); err != nil {
		t.Fatal(err)
	}
}

func click(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	if err := tt.Click(label); err != nil {
		t.Fatalf("click %q: %v, showing %q", label, err, tt.Texts())
	}
	tt.Advance(250 * time.Millisecond)
}

func TestDesktop(t *testing.T) {
	app := newApp(preferences{Name: "小夏"}, "")
	tt := ui.NewTester(app.view, 1056, 664)
	tt.Advance(time.Second)
	shot(t, tt, "home")
	click(t, tt, "入会麦克风")
	if !tt.HasText("入会时开麦") {
		t.Fatal(tt.Texts())
	}
	click(t, tt, "入会麦克风")
	click(t, tt, "网络模式")
	shot(t, tt, "settings")
	click(t, tt, "取消")
	tt.Resize(800, 560)
	shot(t, tt, "compact")
	click(t, tt, "加入会议")
	if !tt.HasText("完整邀请") {
		t.Fatal(tt.Texts())
	}
	tt.Resize(1056, 664)
	click(t, tt, "新建会议")
	defer app.stop()
	deadline := time.Now().Add(4 * time.Second)
	for !tt.HasText("等待朋友加入") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		tt.Frame()
	}
	if !tt.HasText("等待朋友加入") {
		t.Fatal(tt.Texts())
	}
	tt.Advance(time.Second)
	shot(t, tt, "waiting")
	click(t, tt, "复制邀请")
	invitation := tt.Clipboard()
	if !strings.Contains(invitation, "/v1/rooms/") {
		t.Fatal("no invitation on clipboard", invitation)
	}
	friend := newApp(preferences{Name: "林溪"}, "")
	other := ui.NewTester(friend.view, 1056, 664)
	defer friend.stop()
	click(t, other, "会议邀请")
	other.Type(invitation)
	click(t, other, "加入会议")
	deadline = time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		other.Frame()
		state := app.state.Peek()
		if len(state.Others) == 1 && state.Others[0].Status == meeting.Connected {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !tt.HasText("林溪") || !other.HasText("小夏") || app.state.Peek().Others[0].Status != meeting.Connected {
		t.Fatal(tt.Texts(), other.Texts())
	}
	shot(t, tt, "call")
	click(t, tt, "结束会议")
	if !tt.HasText("确认结束") {
		t.Fatal(tt.Texts())
	}
	click(t, tt, "取消")
	click(t, other, "离开会议")
	if !other.HasText("新建会议") {
		t.Fatal(other.Texts())
	}
	deadline = time.Now().Add(3 * time.Second)
	for !tt.HasText("等待朋友加入") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		tt.Frame()
	}
	click(t, tt, "结束会议")
	if !tt.HasText("新建会议") {
		t.Fatal(tt.Texts())
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("untracked reads: %v", u)
	}
}
