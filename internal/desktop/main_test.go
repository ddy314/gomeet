package desktop

import (
	"encoding/json"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ddy314/gomeet/internal/meeting"
	"github.com/ddy314/gomeet/internal/relay"
	"github.com/ddy314/gomeet/internal/relaytest"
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
	old := meeting.InviteBaseURL
	t.Cleanup(func() { meeting.InviteBaseURL = old })
	for _, test := range []struct{ name, base string }{
		{"protocol", ""},
		{"https", "https://ddy314.github.io/gomeet/join/"},
	} {
		t.Run(test.name, func(t *testing.T) {
			meeting.InviteBaseURL = test.base
			testDesktop(t)
		})
	}
}

func testDesktop(t *testing.T) {
	app := newApp(preferences{Name: "小夏"}, "")
	app.endpoint = relaytest.Start(t)
	tt := ui.NewTester(app.view, 1056, 664)
	tt.Advance(time.Second)
	shot(t, tt, "home")
	click(t, tt, "入会麦克风")
	if !tt.HasText("入会时开麦") {
		t.Fatal(tt.Texts())
	}
	click(t, tt, "入会麦克风")
	click(t, tt, "设置")
	shot(t, tt, "settings")
	click(t, tt, "取消")
	tt.Resize(800, 560)
	shot(t, tt, "compact")
	click(t, tt, "加入会议")
	if !tt.HasText("请输入 9 位数字会议号") {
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
	tt.Resize(800, 560)
	click(t, tt, "复制会议号")
	if !tt.HasText("已复制") {
		t.Fatal("missing copy feedback", tt.Texts())
	}
	tt.Advance(2 * time.Second)
	if tt.HasText("已复制") || !tt.HasText("复制会议号") {
		t.Fatal("copy label did not reset", tt.Texts())
	}
	invitation := tt.Clipboard()
	if !relay.ValidCode(invitation) || invitation != app.state.Peek().Invite.Code {
		t.Fatal("no invitation on clipboard", invitation)
	}
	click(t, tt, "复制邀请链接")
	invitation = tt.Clipboard()
	if parsed, err := meeting.ParseInviteURL(invitation); err != nil || parsed.Code != app.state.Peek().Invite.Code {
		t.Fatal("no invitation link on clipboard", invitation, err)
	}
	tt.Resize(1056, 664)
	friend := newApp(preferences{Name: "林溪"}, "")
	friend.endpoint = app.endpoint
	other := ui.NewTester(friend.view, 1056, 664)
	defer friend.stop()
	click(t, other, "会议号")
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
	app.listDevices = testDevices
	click(t, tt, "选择音频设备")
	waitText(t, tt, "选择麦克风")
	shot(t, tt, "call-devices")
	click(t, tt, "音频设置")
	waitText(t, tt, "系统默认（内置麦克风）")
	if !tt.HasText("常规") || tt.HasText("网络") || tt.HasText("Tailscale") {
		t.Fatal(tt.Texts())
	}
	shot(t, tt, "room-settings")
	click(t, tt, "麦克风")
	click(t, tt, "USB 麦克风")
	click(t, tt, "常规")
	click(t, tt, "显示会议时长")
	click(t, tt, "保存")
	if !app.general.Peek().HideTimer || !app.inCall.Peek() || app.audio.Peek().Microphone != "usb" || !tt.HasText("林溪") {
		t.Fatal(tt.Texts())
	}
	click(t, tt, "选择音频设备")
	waitText(t, tt, "选择扬声器")
	click(t, tt, "停用电脑音频")
	if !tt.HasText("启用电脑音频") {
		t.Fatal(tt.Texts())
	}
	click(t, tt, "启用电脑音频")
	if !tt.HasText("打开麦克风") {
		t.Fatal(tt.Texts())
	}
	click(t, other, "设置")
	click(t, other, "离开会议前确认")
	click(t, other, "保存")
	click(t, other, "离开会议")
	if !other.HasText("确认离开") {
		t.Fatal(other.Texts())
	}
	click(t, other, "取消")
	click(t, other, "离开会议")
	click(t, other, "确认离开")
	if !other.HasText("新建会议") {
		t.Fatal(other.Texts())
	}
	deadline = time.Now().Add(3 * time.Second)
	for !tt.HasText("等待朋友加入") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		tt.Frame()
	}
	click(t, tt, "离开会议")
	if !tt.HasText("新建会议") {
		t.Fatal(tt.Texts())
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("untracked reads: %v", u)
	}
}

func waitText(t *testing.T, tt *ui.Tester, want string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasExactText(want) {
			tt.Advance(250 * time.Millisecond)
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("missing %q: %v", want, tt.Texts())
}

func TestAudioMenu(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	app := newApp(preferences{Name: "小夏"}, path)
	app.listDevices = testDevices
	tt := ui.NewTester(app.view, 1056, 664)
	open := func() {
		click(t, tt, "选择音频设备")
		waitText(t, tt, "选择扬声器")
		if !tt.HasText("系统默认（内置麦克风）") || !tt.HasText("系统默认（蓝牙耳机）") {
			t.Fatal(tt.Texts())
		}
	}
	open()
	shot(t, tt, "devices")
	click(t, tt, "内置扬声器")
	open()
	click(t, tt, "USB 麦克风")
	if got := app.audio.Peek(); got.Speaker != "speaker" || got.Microphone != "usb" || app.micOn.Peek() {
		t.Fatal(got)
	}
	data, err := os.ReadFile(path)
	var p preferences
	if err != nil || json.Unmarshal(data, &p) != nil || p.Speaker != "speaker" || p.Microphone != "usb" {
		t.Fatalf("preferences %s, %v", data, err)
	}
	open()
	click(t, tt, "音频设置")
	waitText(t, tt, "刷新设备")
	waitText(t, tt, "USB 麦克风")
	shot(t, tt, "audio-settings")
	click(t, tt, "扬声器")
	shot(t, tt, "audio-select")
	click(t, tt, "内置扬声器")
	click(t, tt, "刷新设备")
	waitText(t, tt, "内置扬声器")
	click(t, tt, "保存")
	click(t, tt, "入会麦克风")
	open()
	click(t, tt, "停用电脑音频")
	if !app.audio.Peek().Disabled || app.micOn.Peek() {
		t.Fatal("did not disable audio")
	}
	click(t, tt, "入会麦克风")
	if app.audio.Peek().Disabled || app.micOn.Peek() {
		t.Fatal("should restore playback only")
	}
	tt.Resize(800, 560)
	open()
	shot(t, tt, "compact-devices")
	tt.Scroll(ui.Point{X: 280, Y: 235}, 0, 160)
	tt.Advance(300 * time.Millisecond)
	click(t, tt, "蓝牙耳机麦克风")
	if app.audio.Peek().Microphone != "headset" {
		t.Fatal("last item unreachable")
	}
	open()
	click(t, tt, "系统默认（蓝牙耳机）")
	if app.audio.Peek().Speaker != "" {
		t.Fatal("did not restore default")
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Fatal(u)
	}
}

func testDevices() (meeting.Devices, error) {
	return meeting.Devices{
		Speakers: []meeting.Device{
			{ID: "hdmi3", Name: "700 Series Chipset Family HD Audio HDMI / DisplayPort 3 Output (Stereo)"},
			{ID: "hdmi2", Name: "700 Series Chipset Family HD Audio HDMI / DisplayPort 2 Output (Stereo)"},
			{ID: "hdmi1", Name: "700 Series Chipset Family HD Audio HDMI / DisplayPort 1 Output (Stereo)"},
			{ID: "speaker", Name: "内置扬声器"},
			{ID: "bt", Name: "蓝牙耳机", Default: true},
		},
		Microphones: []meeting.Device{
			{ID: "mic", Name: "内置麦克风", Default: true},
			{ID: "usb", Name: "USB 麦克风"},
			{ID: "headset", Name: "蓝牙耳机麦克风"},
		},
	}, nil
}

func TestSettingsNavigation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	a := newApp(preferences{Name: "小夏"}, path)
	a.listDevices = testDevices
	tt := ui.NewTester(a.view, 800, 560)
	click(t, tt, "设置")
	shot(t, tt, "general")
	if !tt.HasText("常规设置") {
		t.Fatal(tt.Texts())
	}
	click(t, tt, "入会时静音")
	click(t, tt, "显示会议时长")
	click(t, tt, "离开会议前确认")
	click(t, tt, "音频")
	waitText(t, tt, "系统默认（内置麦克风）")
	click(t, tt, "麦克风")
	click(t, tt, "USB 麦克风")
	click(t, tt, "保存")
	var saved preferences
	buf, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(buf, &saved) != nil {
		t.Fatal(err, string(buf))
	}
	if saved.Microphone != "usb" || saved.General != (generalOptions{StartUnmuted: true, HideTimer: true, ConfirmLeave: true}) {
		t.Fatal(saved)
	}
	if !a.micOn.Peek() || !tt.HasText("入会时开麦") {
		t.Fatal(tt.Texts())
	}
	click(t, tt, "设置")
	click(t, tt, "常规")
	click(t, tt, "入会时静音")
	click(t, tt, "取消")
	if a.preferences() != saved {
		t.Fatal("cancel committed changes", a.preferences())
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Fatal(u)
	}
}

func TestVolumeControls(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	a := newApp(preferences{Name: "测试"}, path)
	a.listDevices = testDevices
	tt := ui.NewTester(a.view, 800, 560)
	open := func() {
		click(t, tt, "设置")
		click(t, tt, "音频")
		waitText(t, tt, "系统默认（内置麦克风）")
	}
	adjust := func(label string, key ui.Key, value string) {
		t.Helper()
		if err := tt.Focus("调节" + label); err != nil {
			t.Fatal(err)
		}
		tt.Key(0, key)
		waitText(t, tt, value)
	}
	open()
	adjust("输出音量", ui.KeyHome, "0%")
	adjust("输入音量", ui.KeyEnd, "200%")
	click(t, tt, "刷新设备")
	waitText(t, tt, "200%")
	click(t, tt, "常规")
	click(t, tt, "音频")
	waitText(t, tt, "0%")
	shot(t, tt, "volume-compact")
	click(t, tt, "保存")
	data, err := os.ReadFile(path)
	var saved preferences
	if err != nil || json.Unmarshal(data, &saved) != nil || saved.Levels.Input.Percent() != 200 || saved.Levels.Output.Percent() != 0 || a.micOn.Peek() {
		t.Fatal("incorrect saved levels", err, saved)
	}
	open()
	click(t, tt, "重置音量")
	waitText(t, tt, "100%")
	click(t, tt, "取消")
	if a.levels != saved.Levels {
		t.Fatal("cancel committed levels")
	}
	open()
	click(t, tt, "重置音量")
	click(t, tt, "保存")
	if a.levels != (meeting.Levels{}) {
		t.Fatal("failed to reset")
	}
}

// Receive volume previews locally, persists on dismiss and never changes
// the input level. Settings has separate save/cancel semantics.
func TestPlaybackVolume(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	base := meeting.Levels{Input: meeting.AtPercent(70), Output: meeting.AtPercent(85), Voices: meeting.AtPercent(60), Shared: meeting.AtPercent(150)}
	a := newApp(preferences{Name: "小夏", Levels: base}, path)
	a.listDevices = testDevices
	a.state.Set(&meeting.State{Self: meeting.Participant{Member: meeting.Member{ID: "a", Name: "小夏", Muted: true}}, Invite: meeting.Invite{Code: "123456789"}, Others: []meeting.Participant{{Member: meeting.Member{ID: "b", Name: "林溪"}, Speaking: true, Status: meeting.Connected}}})
	a.inCall.Set(true)
	a.started = time.Now()
	a.now.Set(a.started)
	a.session = meeting.New()
	tt := ui.NewTester(a.view, 800, 560)
	tt.Advance(time.Second)
	click(t, tt, "音量")
	waitText(t, tt, "播放音量")
	waitText(t, tt, "150%")
	waitText(t, tt, "60%")
	if tt.HasText("输入音量") || tt.HasText("输出音量") {
		t.Fatal("the call mixer should only show two receive levels")
	}
	shot(t, tt, "volume-compact-popup")
	tt.Resize(1056, 664)
	tt.Advance(250 * time.Millisecond)
	shot(t, tt, "volume")
	adjust := func(label string, key ui.Key) {
		t.Helper()
		if err := tt.Focus("调节" + label); err != nil {
			t.Fatal(err)
		}
		tt.Key(0, key)
		tt.Frame()
	}
	adjust("会议人声", ui.KeyHome)
	adjust("共享声音", ui.KeyEnd)
	want := base
	want.Voices = meeting.AtPercent(0)
	want.Shared = meeting.AtPercent(200)
	if a.levels != want {
		t.Fatalf("live balance %+v", a.levels)
	}
	tt.Key(0, ui.KeyEscape)
	tt.Advance(300 * time.Millisecond)
	if tt.HasText("播放音量") || loadPreferences(path).Levels != want {
		t.Fatalf("close/save failed: %+v", loadPreferences(path).Levels)
	}
	click(t, tt, "设置")
	click(t, tt, "音频")
	waitText(t, tt, "200%")
	adjust("共享声音", ui.KeyHome)
	click(t, tt, "取消")
	if a.levels != want || loadPreferences(path).Levels != want {
		t.Fatal("cancel changed balance")
	}
	click(t, tt, "音量")
	click(t, tt, "重置音量")
	if a.levels != (meeting.Levels{Input: base.Input, Output: base.Output}) {
		t.Fatalf("reset changed input or master: %+v", a.levels)
	}
	tt.Key(0, ui.KeyEscape)
	tt.Advance(300 * time.Millisecond)
	if loadPreferences(path).Levels != a.levels {
		t.Fatal("reset not saved")
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Fatal(u)
	}
}
