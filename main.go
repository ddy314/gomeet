package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image/color"
	"image/png"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ddy314/gomeet/internal/meeting"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// Set by private builds with -ldflags "-X main.defaultServer=wss://…".
// An explicit setting, including an empty one for LAN, takes precedence.
var defaultServer string

type generalOptions struct {
	StartUnmuted bool `json:"startUnmuted,omitempty"`
	HideTimer    bool `json:"hideTimer,omitempty"`
	ConfirmLeave bool `json:"confirmLeave,omitempty"`
}

type preferences struct {
	Tail       meeting.TailOptions `json:"tailscale,omitzero"`
	Route      string              `json:"route,omitempty"`
	General    generalOptions      `json:"general,omitzero"`
	Name       string              `json:"name"`
	Server     string              `json:"server"`
	Microphone string              `json:"microphone,omitempty"`
	Speaker    string              `json:"speaker,omitempty"`
}

func main() {
	dir, err := os.UserConfigDir()
	var file string
	prefs := preferences{Server: defaultServer}
	if err == nil {
		file = filepath.Join(dir, "GoMeet", "settings.json")
		if data, err := os.ReadFile(file); err == nil {
			_ = json.Unmarshal(data, &prefs)
		}
	}
	if prefs.Name == "" {
		prefs.Name = "访客"
	}
	if server := os.Getenv("GOMEET_SIGNAL"); server != "" {
		prefs.Server = server
	}
	mygo.App.SetName("GoMeet")
	mygo.App.WhenReady(func() {
		a := newApp(prefs, file)
		if len(os.Args) == 2 && os.Args[1] == "--setup-tailscale" {
			a.setupTail = true
			a.settings.Set(tailTab)
		}
		win := mygo.NewWindow(mygo.WindowOptions{
			Title: "GoMeet", Width: 1056, Height: 664, MinWidth: 800, MinHeight: 560,
			UseContentSize: true, BackgroundColor: "#131821", Content: ui.View(a.view),
		})
		var buf bytes.Buffer
		if png.Encode(&buf, logo.Image(128, 128, color.White)) == nil {
			_ = win.SetIcon(buf.Bytes())
		}
		win.OnClosed(a.stop)
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}

type app struct {
	tail                         *ui.Signal[meeting.TailOptions]
	setupTail                    bool
	route                        *ui.Signal[string]
	audio                        *ui.Signal[meeting.Audio]
	settings                     *ui.Signal[string]
	general                      *ui.Signal[generalOptions]
	audioError                   *ui.Signal[string]
	listDevices                  func() (meeting.Devices, error)
	file                         string
	name, server, input, errText *ui.Signal[string]
	micOn, busy, inCall          *ui.Signal[bool]
	state                        *ui.Signal[*meeting.State]
	session                      *meeting.Session
	cancel                       context.CancelFunc
	started                      time.Time
	now                          *ui.Signal[time.Time]
}

func newApp(p preferences, file string) *app {
	return &app{
		tail: ui.NewSignal(p.Tail), route: ui.NewSignal(p.Route),
		audio:   ui.NewSignal(meeting.Audio{Microphone: p.Microphone, Speaker: p.Speaker}),
		general: ui.NewSignal(p.General), audioError: ui.NewSignal(""), listDevices: meeting.ListDevices,
		file: file, name: ui.NewSignal(p.Name), server: ui.NewSignal(p.Server), input: ui.NewSignal(""),
		errText: ui.NewSignal(""), settings: ui.NewSignal(""), micOn: ui.NewSignal(p.General.StartUnmuted),
		busy: ui.NewSignal(false), inCall: ui.NewSignal(false), state: ui.NewSignal(&meeting.State{}),
		now: ui.NewSignal(time.Now()),
	}
}

func (a *app) preferences() preferences {
	return preferences{Tail: a.tail.Peek(), Route: a.route.Peek(), Name: strings.TrimSpace(a.name.Peek()), Server: a.server.Peek(), Microphone: a.audio.Peek().Microphone, Speaker: a.audio.Peek().Speaker, General: a.general.Peek()}
}

func (a *app) save(p preferences) error {
	if a.file == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(a.file), 0700); err != nil {
		return err
	}
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return os.WriteFile(a.file, data, 0600)
}

func (a *app) stop() {
	if a.cancel != nil {
		a.cancel()
	}
	a.session = nil
	a.cancel = nil
}

func (a *app) leave() {
	a.stop()
	a.busy.Set(false)
	a.inCall.Set(false)
	a.settings.Set("")
	a.micOn.Set(a.general.Peek().StartUnmuted && !a.audio.Peek().Disabled)
}

func (a *app) connect(create bool) {
	if a.session != nil {
		return
	}
	config := meeting.Config{Tail: a.tail.Peek(), Route: a.route.Peek(), Create: create, Name: a.name.Peek(), Input: a.input.Peek(), Server: a.server.Peek(), MicOn: a.micOn.Peek(), Audio: a.audio.Peek()}
	if _, err := config.Resolve(); err != nil {
		a.errText.Set(err.Error())
		return
	}
	a.errText.Set("")
	a.busy.Set(true)
	ctx, cancel := context.WithCancel(context.Background())
	session := meeting.New()
	a.session, a.cancel = session, cancel
	view := ui.Current()
	go func() {
		err := session.Run(ctx, config, func(state meeting.State) {
			view.Post(func() {
				if a.session != session {
					return
				}
				if !a.inCall.Peek() {
					a.started = time.Now()
					a.now.Set(a.started)
					a.busy.Set(false)
					_ = a.save(a.preferences())
				}
				a.state.Set(&state)
				a.inCall.Set(true)
			})
		})
		view.Post(func() {
			if a.session != session {
				return
			}
			a.leave()
			if err != nil {
				a.errText.Set(err.Error())
			}
		})
	}()
}

func (a *app) view() {
	c := ui.Current()
	theme := *ui.DarkTheme()
	theme.Background, theme.Surface, theme.Border = dark, raised, line
	theme.SurfaceHover, theme.SurfacePressed = hover, tile
	theme.Inverse, theme.InverseText = hover, foreground
	theme.MenuHighlight, theme.MenuHighlightText = hover, white
	theme.Accent, theme.AccentHover, theme.AccentPressed = blue, blueHover, blueDown
	theme.Text, theme.TextMuted = foreground, light
	theme.Font = "Inter, Segoe UI, Noto Sans CJK SC, Microsoft YaHei UI, sans-serif"
	theme.FontSize = 15
	c.SetTheme(&theme)
	var tick func()
	var stop func()
	tick = func() {
		a.now.Set(time.Now())
		stop = c.After(time.Second, tick)
	}
	stop = c.After(time.Second, tick)
	ui.OnCleanup(func() { stop(); a.stop() })
	ui.Show(a.inCall, a.roomView, a.home)
	ui.DialogFor(a.settings, a.settingsPanel)
}

func (a *app) clock() string {
	now := a.now.Get()
	day := []string{"日", "一", "二", "三", "四", "五", "六"}[now.Weekday()]
	return now.Format("15:04    1月2日") + "  周" + day
}

func (a *app) elapsed() string {
	seconds := max(0, int(a.now.Get().Sub(a.started).Seconds()))
	if seconds >= 3600 {
		return fmt.Sprintf("%02d:%02d:%02d", seconds/3600, seconds/60%60, seconds%60)
	}
	return fmt.Sprintf("%02d:%02d", seconds/60, seconds%60)
}
