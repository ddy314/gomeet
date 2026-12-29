package desktop

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestOldSettingsCannotOverrideServer(t *testing.T) {
	var p preferences
	if err := json.Unmarshal([]byte(`{"name":"小雨","server":"wss://unused.invalid","route":"direct4","tailscale":{"enabled":true},"microphone":"mic1","speaker":"out1"}`), &p); err != nil {
		t.Fatal(err)
	}
	a := newApp(p, "")
	tt := ui.NewTester(a.view, 800, 560)
	if a.name.Peek() != "小雨" || a.audio.Peek().Microphone != "mic1" || a.audio.Peek().Speaker != "out1" {
		t.Fatal("lost preferences")
	}
	check := func() {
		for _, s := range []string{"网络模式", "网络设置", "Tailscale", "局域网", "信令地址", "完整邀请", "粘贴邀请", "双栈直连"} {
			if tt.HasText(s) {
				t.Fatal(s)
			}
		}
	}
	check()
	click(t, tt, "设置")
	check()
	click(t, tt, "保存")
	b, _ := json.Marshal(a.preferences())
	if strings.Contains(string(b), "server") || strings.Contains(string(b), "tailscale") || strings.Contains(string(b), "route") {
		t.Fatal(string(b))
	}
}
