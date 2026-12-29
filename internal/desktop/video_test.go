package desktop

import (
	"context"
	"image"
	"image/color"
	"image/draw"
	"testing"
	"time"

	"github.com/ddy314/gomeet/internal/capture"
	"github.com/ddy314/gomeet/internal/meeting"
	"github.com/egoist/mygo/ui"
)

func TestShareUI(t *testing.T) {
	a := newApp(preferences{Name: "小夏"}, "")
	a.listSources = func(context.Context) ([]capture.Source, error) {
		return []capture.Source{{Name: "整个屏幕"}, {Name: "单个窗口", Window: true}}, nil
	}
	state := meeting.State{Self: meeting.Participant{Member: meeting.Member{Name: "小夏", ID: "a", Muted: true}}, Invite: meeting.Invite{Code: "123456789"}, Others: []meeting.Participant{{Member: meeting.Member{Name: "林溪", ID: "b"}, Status: meeting.Connected}}}
	a.state.Set(&state)
	a.inCall.Set(true)
	a.started = time.Now()
	a.now.Set(a.started)
	tt := ui.NewTester(a.view, 800, 560)
	tt.Advance(time.Second)
	shot(t, tt, "compact-call")
	click(t, tt, "共享屏幕")
	waitText(t, tt, "整个屏幕")
	shot(t, tt, "share")
	click(t, tt, "共享电脑音频")
	shot(t, tt, "sound-on")
	click(t, tt, "取消")
	if tt.HasText("开始共享") {
		t.Fatal("dialog did not close")
	}
	sharing := state
	sharing.Self.Screen = &meeting.Picture{}
	sharing.Self.ComputerSound = true
	a.state.Set(&sharing)
	tt.Frame()
	tt.Advance(time.Second)
	shot(t, tt, "sending")
	if !tt.HasText("停止共享") || !tt.HasText("共享电脑音频") {
		t.Fatal(tt.Texts())
	}
	receiving := state
	img := image.NewRGBA(image.Rect(0, 0, 1280, 720))
	draw.Draw(img, img.Rect, image.NewUniform(color.RGBA{30, 115, 210, 255}), image.Point{}, draw.Src)
	receiving.Others[0].Screen = meeting.NewPicture(img)
	receiving.Others[0].ComputerSound = true
	a.state.Set(&receiving)
	tt.Frame()
	tt.Advance(time.Second)
	shot(t, tt, "receiving")
	_, _, blue, _ := tt.Image().At(300, 272).RGBA()
	if blue < 180*257 {
		t.Fatal("the shared image is not visible")
	}
	click(t, tt, "切换专注模式")
	if !tt.HasText("林溪 的屏幕") {
		t.Fatal(tt.Texts())
	}
}
