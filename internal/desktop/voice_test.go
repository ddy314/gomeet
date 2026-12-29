package desktop

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/ddy314/gomeet/internal/voice"
	"github.com/egoist/mygo/ui"
)

func testVoice() *voice.Profile {
	return &voice.Profile{Version: 1, Shape: [64]float32{1, -1, 1, -1, 1, -1, 1, -1}}
}

func TestVoiceSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte(`{"name":"小夏"}`), 0644); err != nil {
		t.Fatal(err)
	}
	a := newApp(loadPreferences(path), path)
	a.listDevices = testDevices
	finish := make(chan struct{})
	a.enrollVoice = func(ctx context.Context, device string, progress func(int)) (*voice.Profile, error) {
		if device != "usb" {
			return nil, errors.New("未使用选定的麦克风")
		}
		progress(42)
		select {
		case <-finish:
			return testVoice(), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	tt := ui.NewTester(a.view, 800, 560)
	defer tt.Close()
	click(t, tt, "设置")
	click(t, tt, "音频")
	waitText(t, tt, "系统默认（内置麦克风）")
	click(t, tt, "麦克风")
	click(t, tt, "USB 麦克风")
	click(t, tt, voiceTab)
	shot(t, tt, "voice-start")
	click(t, tt, "开始录制")
	waitText(t, tt, "录制中，请朗读  42%")
	shot(t, tt, "voice-progress")
	close(finish)
	waitText(t, tt, "已录制声音特征")
	shot(t, tt, "voice-ready")
	if a.audio.Peek().Voice != nil || loadPreferences(path).Voice != nil {
		t.Fatal("unsaved profile escaped dialog")
	}
	click(t, tt, "常规")
	click(t, tt, voiceTab)
	click(t, tt, "GPU 加速")
	click(t, tt, "保存")
	p := loadPreferences(path)
	if !p.Voice.Valid() || *p.Voice != *testVoice() || !p.VoiceEnabled || !p.VoiceGPU || p.Microphone != "usb" {
		t.Fatal(p)
	}
	if info, err := os.Stat(path); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0600) {
		t.Fatal("settings file is not private", info, err)
	}
	click(t, tt, "选择音频设备")
	waitText(t, tt, "选择麦克风")
	click(t, tt, "内置麦克风")
	if saved := loadPreferences(path); saved.Microphone != "mic" || !saved.Voice.Valid() || !saved.VoiceEnabled || !saved.VoiceGPU {
		t.Fatal(saved)
	}
	a.enrollVoice = func(context.Context, string, func(int)) (*voice.Profile, error) {
		return nil, errors.New("录音太轻，请靠近麦克风后重试")
	}
	click(t, tt, "设置")
	click(t, tt, voiceTab)
	click(t, tt, "重新录制")
	waitText(t, tt, "录音太轻，请靠近麦克风后重试")
	shot(t, tt, "voice-error")
	click(t, tt, "保存")
	if p := loadPreferences(path); !p.Voice.Valid() || *p.Voice != *testVoice() {
		t.Fatal("failed rerecording replaced profile")
	}

	a.started = time.Now()
	a.inCall.Set(true)
	tt.Frame()
	open := func() {
		click(t, tt, "设置")
		click(t, tt, voiceTab)
		if tt.HasText("重新录制") || tt.HasText("开始录制") || !tt.HasText("请先离开会议") {
			t.Fatal(tt.Texts())
		}
	}
	open()
	shot(t, tt, "voice-during-call")
	click(t, tt, "个人语音增强")
	click(t, tt, "保存")
	if a.audio.Peek().VoiceEnabled || !loadPreferences(path).Voice.Valid() {
		t.Fatal("disable lost profile or did not apply")
	}
	open()
	click(t, tt, "删除")
	click(t, tt, "取消")
	if !a.audio.Peek().Voice.Valid() {
		t.Fatal("cancel committed deletion")
	}
	open()
	click(t, tt, "删除")
	if tt.HasText("开始录制") || !tt.HasText("保存后将删除声音特征") {
		t.Fatal(tt.Texts())
	}
	a.file = filepath.Dir(path) // Cannot replace a directory with the settings file.
	click(t, tt, "保存")
	if !tt.HasText("无法保存设置") || !a.audio.Peek().Voice.Valid() || !loadPreferences(path).Voice.Valid() {
		t.Fatal("failed save committed deletion", tt.Texts())
	}
	shot(t, tt, "voice-save-error")
	a.file = path
	click(t, tt, "保存")
	if p := loadPreferences(path); p.Voice != nil || p.VoiceGPU || p.VoiceEnabled || a.audio.Peek().Voice != nil {
		t.Fatal(p)
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Fatal(u)
	}
}

func TestVoiceCaptureCancellation(t *testing.T) {
	a := newApp(preferences{Name: "测试"}, filepath.Join(t.TempDir(), "settings.json"))
	stopped := make(chan struct{}, 1)
	a.enrollVoice = func(ctx context.Context, _ string, progress func(int)) (*voice.Profile, error) {
		progress(42)
		<-ctx.Done()
		progress(100)
		stopped <- struct{}{}
		return testVoice(), nil
	}
	tt := ui.NewTester(a.view, 800, 560)
	record := func() {
		click(t, tt, "开始录制")
		waitText(t, tt, "录制中，请朗读  42%")
	}
	checkStopped := func() {
		t.Helper()
		select {
		case <-stopped:
		case <-time.After(time.Second):
			t.Fatal("capture not canceled")
		}
	}
	click(t, tt, "设置")
	click(t, tt, voiceTab)
	record()
	click(t, tt, "取消录制")
	checkStopped()
	record()
	click(t, tt, "常规")
	checkStopped()
	click(t, tt, voiceTab)
	record()
	tt.Key(0, ui.KeyEscape)
	checkStopped()
	click(t, tt, "设置")
	click(t, tt, voiceTab)
	record()
	a.busy.Set(true)
	tt.Frame()
	checkStopped()
	a.busy.Set(false)
	tt.Frame()
	record()
	tt.Close()
	checkStopped()
}

func TestInvalidVoiceSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	for _, profile := range []string{`null`, `{"version":1,"shape":[1]}`, `{"version":2,"shape":[1]}`, `{"version":1,"shape":[1,"bad"]}`} {
		if err := os.WriteFile(path, []byte(`{"name":"测试","voiceEnabled":true,"voiceGPU":true,"voice":`+profile+`}`), 0600); err != nil {
			t.Fatal(err)
		}
		p := loadPreferences(path)
		if p.Name != "测试" || p.Voice != nil || p.VoiceEnabled || p.VoiceGPU {
			t.Fatal(p)
		}
	}
}
