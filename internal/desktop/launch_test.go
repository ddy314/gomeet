package desktop

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/ddy314/gomeet/internal/meeting"
	"github.com/ddy314/gomeet/internal/relaytest"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

func TestInvitationLaunch(t *testing.T) {
	host := newApp(preferences{Name: "发起人"}, "")
	host.endpoint = relaytest.Start(t)
	room := ui.NewTester(host.view, 1056, 664)
	defer room.Close()
	click(t, room, "新建会议")
	waitText(t, room, "等待朋友加入")
	link := "gomeet://join/" + host.state.Peek().Invite.Code
	for _, timing := range []string{"startup", "running", "settings"} {
		t.Run(timing, func(t *testing.T) {
			a := newApp(preferences{Name: "朋友", General: generalOptions{StartUnmuted: true}}, "")
			a.endpoint = host.endpoint
			if timing == "startup" {
				a.receiveInvite(link)
			}
			tt := ui.NewTester(a.view, 800, 560)
			defer tt.Close()
			switch timing {
			case "running":
				a.receiveInvite(link)
			case "settings":
				click(t, tt, "设置")
				a.receiveInvite(link)
				tt.Frame()
				if a.session != nil {
					t.Fatal("started a meeting while editing settings")
				}
				click(t, tt, "取消")
			}
			waitText(t, tt, "发起人")
			if a.state.Peek().Invite != host.state.Peek().Invite || !a.state.Peek().Self.Muted || a.micOn.Peek() || !a.preferences().General.StartUnmuted {
				t.Fatal("wrong room, microphone or saved preferences")
			}
			session := a.session
			a.receiveInvite("gomeet://join/111222333")
			tt.Frame()
			if a.session != session || a.invitation.Peek() != "" {
				t.Fatal("an external link interrupted or queued another meeting")
			}
			click(t, tt, "离开会议")
			if a.session != nil || !a.micOn.Peek() {
				t.Fatal("failed to return to the original join preference")
			}
		})
	}
}

func TestInvalidInvitationLaunch(t *testing.T) {
	a := newApp(preferences{Name: "朋友"}, "")
	tt := ui.NewTester(a.view, 800, 560)
	defer tt.Close()
	a.receiveInvite("gomeet://join/123456789?server=evil")
	waitText(t, tt, "邀请链接无效，请使用完整的 GoMeet 邀请链接")
	if a.session != nil || a.input.Peek() != "" {
		t.Fatal("accepted injected URL")
	}
	a.receiveInvite("gomeet://join/123456789")
	waitText(t, tt, "请将有效的 client.json 放到程序旁边，然后重新打开 GoMeet")
}

func TestUpdateWaitsForIdleAndDropsLaunchURL(t *testing.T) {
	var args []string
	a := newApp(preferences{Name: "访客"}, "")
	u := &updates{version: "1.0.1", status: ui.NewSignal(""), banner: ui.NewSignal(""),
		relaunch: func(v ...string) { args = v }}
	a.updates = u
	result := func(r updateResult) {
		u.cancel = func() {}
		u.done = make(chan updateResult, 1)
		u.done <- r
		a.updateTick()
	}
	advance := func() {
		a.now.Set(a.now.Peek().Add(time.Minute))
		a.updateTick()
	}
	result(updateResult{err: errors.New("offline")})
	if u.next != a.now.Peek().Add(15*time.Minute) || u.pending != nil {
		t.Fatal("failed check should retry later")
	}
	a.busy.Set(true)
	result(updateResult{update: &mygo.Update{Version: "1.0.2"}})
	if u.pending == nil || u.done != nil {
		t.Fatal("must not start installation while connecting")
	}
	a.busy.Set(false)
	a.session = meeting.New()
	a.inCall.Set(true)
	// A download started before a call may finish while it is active.
	result(updateResult{})
	advance()
	if !u.ready || args != nil || !u.restart.IsZero() {
		t.Fatal("restarted during meeting")
	}
	a.leave()
	advance()
	if u.banner.Peek() == "" {
		t.Fatal("no restart warning")
	}
	a.settings.Set(generalTab)
	advance()
	if args != nil || !u.restart.IsZero() {
		t.Fatal("restarted with settings open")
	}
	a.settings.Set("")
	advance()
	if args != nil {
		t.Fatal("skipped the fresh countdown")
	}
	advance()
	if !slices.Equal(args, []string{"--updated"}) {
		t.Fatal("must replace original launch arguments", args)
	}
}
