package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/ddy314/gomeet/internal/meeting"
	"github.com/ddy314/gomeet/internal/voice"
	"github.com/egoist/mygo/ui"
)

const ssmLabel = "SSM 流式增强（实验性）"

func testVoice() *voice.Profile {
	p := &voice.Profile{Version: 2, Shape: [64]float32{1, -1, 1, -1, 1, -1, 1, -1}}
	for i := range p.Templates {
		p.Templates[i] = p.Shape
	}
	return p
}

func TestVoiceSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte(`{"name":"小夏","noiseDisabled":true}`), 0644); err != nil {
		t.Fatal(err)
	}
	a := newApp(loadPreferences(path), path)
	a.listDevices = testDevices
	resume := make(chan struct{})
	a.enrollVoice = func(ctx context.Context, device string, finish <-chan struct{}, progress func(meeting.EnrollProgress)) (*voice.Profile, error) {
		if device != "usb" {
			return nil, errors.New("未使用选定的麦克风")
		}
		progress(meeting.EnrollProgress{Seconds: meeting.EnrollMinimum - 1})
		select {
		case <-resume:
			progress(meeting.EnrollProgress{Seconds: meeting.EnrollMinimum, Speaking: true})
		case <-ctx.Done():
			return nil, ctx.Err()
		}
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
	waitText(t, tt, "有效语音  7 / 60 秒")
	waitText(t, tt, "等待说话")
	if sw, ok := tt.AccessByRole(ui.RoleSwitch, ssmLabel); !ok || !sw.Disabled || sw.Offscreen || sw.Bounds != sw.UnclippedBounds {
		t.Fatalf("SSM switch must be visible and disabled during enrollment: %+v", sw)
	}
	shot(t, tt, "voice-paused")
	_ = tt.Click("完成录制")
	close(resume)
	waitText(t, tt, "有效语音  8 / 60 秒")
	waitText(t, tt, "正在说话")
	shot(t, tt, "voice-progress")
	click(t, tt, "完成录制")
	waitText(t, tt, "已录制声音特征")
	shot(t, tt, "voice-ready")
	if a.audio.Peek().Voice != nil || loadPreferences(path).Voice != nil {
		t.Fatal("unsaved profile escaped dialog")
	}
	click(t, tt, "常规")
	click(t, tt, voiceTab)
	click(t, tt, "GPU 加速")
	click(t, tt, ssmLabel)
	click(t, tt, "保存")
	p := loadPreferences(path)
	if !p.Voice.Valid() || *p.Voice != *testVoice() || !p.VoiceEnabled || p.NoiseDisabled || !p.VoiceGPU || !p.VoiceSSM || p.Microphone != "usb" {
		t.Fatal(p)
	}
	if info, err := os.Stat(path); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0600) {
		t.Fatal("settings file is not private", info, err)
	}
	click(t, tt, "选择音频设备")
	waitText(t, tt, "选择麦克风")
	click(t, tt, "内置麦克风")
	if saved := loadPreferences(path); saved.Microphone != "mic" || !saved.Voice.Valid() || !saved.VoiceEnabled || !saved.VoiceGPU || !saved.VoiceSSM {
		t.Fatal(saved)
	}
	a.enrollVoice = func(context.Context, string, <-chan struct{}, func(meeting.EnrollProgress)) (*voice.Profile, error) {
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
	if a.audio.Peek().VoiceEnabled || a.audio.Peek().NoiseDisabled || !loadPreferences(path).Voice.Valid() {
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
	if p := loadPreferences(path); p.Voice != nil || !p.VoiceGPU || p.VoiceEnabled || p.NoiseDisabled || a.audio.Peek().Voice != nil {
		t.Fatal(p)
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Fatal(u)
	}
}

func TestVoiceSSMSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	a := newApp(preferences{Name: "小夏"}, path)
	tt := ui.NewTester(a.view, 800, 560)
	defer tt.Close()
	open := func(want bool) {
		t.Helper()
		click(t, tt, "设置")
		click(t, tt, voiceTab)
		for _, name := range []string{"个人语音增强", ssmLabel, "GPU 加速"} {
			sw, ok := tt.AccessByRole(ui.RoleSwitch, name)
			if !ok || sw.Offscreen || sw.Bounds != sw.UnclippedBounds {
				t.Fatalf("missing or clipped switch %q: %+v", name, sw)
			}
			if name == ssmLabel && (sw.Disabled || sw.Checked != want) {
				t.Fatalf("expected SSM available and checked=%t: %+v", want, sw)
			}
		}
	}
	open(false)
	click(t, tt, ssmLabel)
	click(t, tt, "取消")
	if a.audio.Peek().VoiceSSM || loadPreferences(path).VoiceSSM {
		t.Fatal("canceled SSM change was applied")
	}
	open(false)
	click(t, tt, ssmLabel)
	click(t, tt, "常规")
	click(t, tt, "保存")
	for _, p := range []preferences{a.preferences(), loadPreferences(path)} {
		if !p.VoiceSSM || p.VoiceGPU || p.VoiceEnabled || p.NoiseDisabled || p.Voice != nil {
			t.Fatalf("SSM should work independently of GPU and enrollment: %+v", p)
		}
	}
	open(true)
	shot(t, tt, "voice-ssm")
	click(t, tt, ssmLabel)
	click(t, tt, "保存")
	if a.audio.Peek().VoiceSSM || loadPreferences(path).VoiceSSM {
		t.Fatal("failed to return to the default model")
	}
}

func TestVoiceCaptureCancellation(t *testing.T) {
	a := newApp(preferences{Name: "测试"}, filepath.Join(t.TempDir(), "settings.json"))
	stopped := make(chan struct{}, 1)
	a.enrollVoice = func(ctx context.Context, _ string, _ <-chan struct{}, progress func(meeting.EnrollProgress)) (*voice.Profile, error) {
		progress(meeting.EnrollProgress{Seconds: 42, Speaking: true})
		<-ctx.Done()
		progress(meeting.EnrollProgress{Seconds: meeting.EnrollTarget})
		stopped <- struct{}{}
		return testVoice(), nil
	}
	tt := ui.NewTester(a.view, 800, 560)
	record := func() {
		click(t, tt, "开始录制")
		waitText(t, tt, "有效语音  42 / 60 秒")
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
		if p.Name != "测试" || p.Voice != nil || p.VoiceEnabled || !p.VoiceGPU {
			t.Fatal(p)
		}
	}
}

func TestVoiceUnifiedModes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	old := &voice.Profile{Version: 1, Shape: testVoice().Shape}
	legacy := preferences{Name: "小夏", Voice: old, VoiceEnabled: true, NoiseDisabled: true}
	data, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	a := newApp(loadPreferences(path), path)
	a.listDevices = testDevices
	tt := ui.NewTester(a.view, 800, 560)
	defer tt.Close()
	check := func(noise, personal bool) {
		t.Helper()
		for _, p := range []preferences{a.preferences(), loadPreferences(path)} {
			if p.NoiseDisabled == noise || p.VoiceEnabled != personal || !p.Voice.Valid() || *p.Voice != *old {
				t.Fatalf("want denoise=%t, personal=%t; got %+v", noise, personal, p)
			}
		}
	}
	audio := func() {
		t.Helper()
		click(t, tt, "音频")
		waitText(t, tt, "系统默认（内置麦克风）")
	}
	check(true, true)
	click(t, tt, "设置")
	click(t, tt, voiceTab)
	if !tt.HasText("旧版声音特征仍可使用") {
		t.Fatal(tt.Texts())
	}
	shot(t, tt, "voice-legacy")
	audio()
	waitText(t, tt, "关闭降噪会同时关闭个人语音增强")
	shot(t, tt, "audio-personal")
	click(t, tt, "麦克风降噪")
	click(t, tt, "取消")
	check(true, true)

	click(t, tt, "设置")
	audio()
	click(t, tt, "麦克风降噪")
	click(t, tt, "保存")
	check(false, false)

	click(t, tt, "设置")
	click(t, tt, voiceTab)
	click(t, tt, "个人语音增强")
	audio()
	waitText(t, tt, "关闭降噪会同时关闭个人语音增强")
	click(t, tt, "保存")
	check(true, true)

	click(t, tt, "设置")
	audio()
	click(t, tt, "麦克风降噪")
	click(t, tt, "麦克风降噪")
	shot(t, tt, "audio-general")
	click(t, tt, "保存")
	check(true, false)
}

func TestVoiceAutomaticEnrollment(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	a := newApp(preferences{Name: "小夏"}, path)
	reachTarget := make(chan struct{})
	a.enrollVoice = func(ctx context.Context, _ string, finish <-chan struct{}, progress func(meeting.EnrollProgress)) (*voice.Profile, error) {
		progress(meeting.EnrollProgress{Seconds: 36, Speaking: true})
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-finish:
			return nil, errors.New("unexpected manual finish")
		case <-reachTarget:
			progress(meeting.EnrollProgress{Seconds: meeting.EnrollTarget})
			return testVoice(), nil
		}
	}
	tt := ui.NewTester(a.view, 800, 560)
	defer tt.Close()
	if a.audio.Peek().NoiseDisabled || a.audio.Peek().VoiceGPU {
		t.Fatal("default mode should be general denoising with CPU")
	}
	click(t, tt, "设置")
	click(t, tt, voiceTab)
	click(t, tt, "GPU 加速")
	click(t, tt, "保存")
	if p := loadPreferences(path); !p.VoiceGPU || p.NoiseDisabled || p.VoiceEnabled || p.Voice != nil {
		t.Fatal("GPU choice should persist without a profile", p)
	}
	click(t, tt, "设置")
	click(t, tt, voiceTab)
	click(t, tt, "开始录制")
	waitText(t, tt, "有效语音  36 / 60 秒")
	waitText(t, tt, readingPrompts[3][0])
	shot(t, tt, "voice-reading")
	click(t, tt, "换一段")
	waitText(t, tt, readingPrompts[4][0])
	close(reachTarget)
	waitText(t, tt, "已录制声音特征")
	click(t, tt, "取消")
	if p := a.preferences(); p.VoiceEnabled || p.Voice != nil || !p.VoiceGPU {
		t.Fatal("cancel committed the new profile", p)
	}
}
