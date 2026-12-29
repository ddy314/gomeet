package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ddy314/gomeet/internal/meeting"
	"github.com/egoist/mygo/ui"
)

func TestRoutePicker(t *testing.T) {
	a := newApp(preferences{Name: "测试", Server: "wss://example.org"}, filepath.Join(t.TempDir(), "settings.json"))
	tt := ui.NewTester(a.view, 800, 560)
	tt.Advance(time.Second)
	click(t, tt, "设置")
	click(t, tt, "网络")
	click(t, tt, "双栈直连")
	shot(t, tt, "route-settings")
	click(t, tt, "取消")
	if a.route.Peek() != meeting.System {
		t.Fatal("cancel changed mode")
	}
	click(t, tt, "设置")
	click(t, tt, "网络")
	click(t, tt, "直连 IPv4")
	click(t, tt, "保存")
	if a.route.Peek() != meeting.Direct4 || a.preferences().Route != meeting.Direct4 {
		t.Fatal("save failed")
	}
}

func TestTailSettings(t *testing.T) {
	a := newApp(preferences{Name: "测试", Server: "wss://example.org"}, filepath.Join(t.TempDir(), "settings.json"))
	tt := ui.NewTester(a.view, 800, 560)
	tt.Advance(time.Second)
	click(t, tt, "设置")
	click(t, tt, "Tailscale")
	click(t, tt, "通过 Tailscale 新建会议")
	click(t, tt, "保存")
	if a.tail.Peek().Enabled || !tt.HasText("请填写发起人设备") {
		t.Fatal("missing validation", tt.Texts())
	}
	click(t, tt, "本机 Tailscale IPv4")
	tt.Type("100.87.12.34")
	click(t, tt, "保存")
	if !a.tail.Peek().Enabled || a.tail.Peek().Address != "100.87.12.34" || a.server.Peek() != "wss://example.org" {
		t.Fatal("bad save", tt.Texts())
	}
	click(t, tt, "网络模式")
	shot(t, tt, "tailscale")
	click(t, tt, "独立客户端")
	if tt.HasText("本机混合端口") {
		t.Fatal("wrong transport")
	}
	click(t, tt, "取消")
	if a.tail.Peek().System {
		t.Fatal("cancel changed settings")
	}
	// A fixed test invitation keeps this UI test independent of the live listener.
	a.state.Set(&meeting.State{Hosting: true, Self: meeting.Participant{Member: meeting.Member{Name: "测试", Muted: true}}, Invite: meeting.Invite{Server: "gomeet-ts://100.87.12.34/" + strings.Repeat("A", 43), Code: "ABCDEFGH2345"}})
	a.started = time.Now()
	a.inCall.Set(true)
	waitText(t, tt, "等待朋友加入")
	click(t, tt, "复制邀请")
	if !strings.HasPrefix(tt.Clipboard(), "gomeet-ts://100.87.12.34/") {
		t.Fatal("wrong invite")
	}
	shot(t, tt, "tailscale-room")
	click(t, tt, "结束会议")
}

func TestOpenTailSetup(t *testing.T) {
	a := newApp(preferences{Name: "访客"}, "")
	a.setupTail = true
	a.settings.Set(tailTab)
	tt := ui.NewTester(a.view, 1056, 664)
	tt.Advance(time.Second)
	if !tt.HasText("Tailscale 会议") {
		t.Fatal(tt.Texts())
	}
	shot(t, tt, "tailscale-setup")
	click(t, tt, "保存")
	if !tt.HasText("请填写发起人设备") {
		t.Fatal("setup did not enable hosting")
	}
	click(t, tt, "取消")
	if a.tail.Peek().Enabled {
		t.Fatal("cancel enabled hosting")
	}
}
