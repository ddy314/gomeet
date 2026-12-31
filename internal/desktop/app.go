package desktop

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

	"github.com/ddy314/gomeet/internal/capture"
	"github.com/ddy314/gomeet/internal/meeting"
	"github.com/ddy314/gomeet/internal/relay"
	"github.com/ddy314/gomeet/internal/voice"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

func loadProfile() relay.Endpoint {
	path := os.Getenv("GOMEET_PROFILE")
	if path == "" {
		exe, err := os.Executable()
		if err != nil {
			return relay.Endpoint{}
		}
		path = filepath.Join(filepath.Dir(exe), "client.json")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return relay.Endpoint{}
	}
	var endpoint relay.Endpoint
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if d.Decode(&endpoint) != nil || !json.Valid(data) {
		return relay.Endpoint{}
	}
	if _, err := endpoint.TLS(); err != nil {
		return relay.Endpoint{}
	}
	return endpoint
}

type generalOptions struct {
	StartUnmuted bool `json:"startUnmuted,omitempty"`
	HideTimer    bool `json:"hideTimer,omitempty"`
	ConfirmLeave bool `json:"confirmLeave,omitempty"`
}

type preferences struct {
	NoiseDisabled bool           `json:"noiseDisabled,omitempty"`
	Voice         *voice.Profile `json:"voice,omitempty"`
	VoiceEnabled  bool           `json:"voiceEnabled,omitempty"`
	VoiceGPU      bool           `json:"voiceGPU,omitempty"`
	VoiceSSM      bool           `json:"voiceSSM,omitempty"`
	Levels        meeting.Levels `json:"levels,omitzero"`
	General       generalOptions `json:"general,omitzero"`
	Name          string         `json:"name"`
	Microphone    string         `json:"microphone,omitempty"`
	Speaker       string         `json:"speaker,omitempty"`
}

func (p preferences) audio(disabled bool) meeting.Audio {
	return meeting.Audio{
		Microphone: p.Microphone, Speaker: p.Speaker, NoiseDisabled: p.NoiseDisabled, Disabled: disabled,
		Voice: p.Voice, VoiceEnabled: p.VoiceEnabled, VoiceGPU: p.VoiceGPU, VoiceSSM: p.VoiceSSM,
	}
}

func loadPreferences(file string) preferences {
	var p preferences
	if data, err := os.ReadFile(file); err == nil {
		if json.Unmarshal(data, &p) != nil || !p.Voice.Valid() {
			// Unmarshal can partially populate the profile even on error.
			p.Voice, p.VoiceEnabled = nil, false
		} else if p.VoiceEnabled {
			// Older releases allowed personal enhancement without denoising.
			p.NoiseDisabled = false
		}
	}
	return p
}

func Run() {
	mygo.App.SetName("GoMeet")
	if !mygo.App.RequestSingleInstanceLock() {
		return
	}
	registerErr := mygo.App.RegisterURLScheme("gomeet")
	dir, err := os.UserConfigDir()
	var file string
	var prefs preferences
	if err == nil {
		file = filepath.Join(dir, "GoMeet", "settings.json")
		prefs = loadPreferences(file)
	}
	if prefs.Name == "" {
		prefs.Name = "访客"
	}
	a := newApp(prefs, file)
	a.endpoint = loadProfile()
	if registerErr != nil {
		log.Printf("注册邀请链接失败: %v", registerErr)
		a.errText.Set("无法注册邀请链接，可将链接粘贴到会议号输入框")
	}
	mygo.App.OnOpenURL(func(raw string) {
		if a.viewContext == nil {
			a.receiveInvite(raw)
			return
		}
		a.viewContext.Post(func() { a.receiveInvite(raw) })
	})
	a.updates = newUpdates()
	mygo.App.WhenReady(func() {
		win := mygo.NewWindow(mygo.WindowOptions{
			Title: "GoMeet", Width: 1056, Height: 664, MinWidth: 800, MinHeight: 560,
			UseContentSize: true, BackgroundColor: "#101318", Content: ui.View(a.view),
		})
		a.window = win
		mygo.App.OnSecondInstance(func(_ []string, _ string) {
			if win.IsMinimized() {
				win.Restore()
			}
			win.Show()
			win.Focus()
			// MyGo delivers the URL to OnOpenURL after this callback.
		})
		var buf bytes.Buffer
		if png.Encode(&buf, logo.Image(128, 128, color.White)) == nil {
			_ = win.SetIcon(buf.Bytes())
		}
		win.OnClosed(a.stop)
	})
	err = mygo.App.Run()
	// Never exit in the middle of replacing the portable application files.
	a.updates.close()
	if err != nil {
		log.Fatal(err)
	}
}

type app struct {
	window               screenWindow
	viewContext          *ui.Context
	endpoint             relay.Endpoint
	levels               meeting.Levels
	audio                *ui.Signal[meeting.Audio]
	settings             *ui.Signal[string]
	general              *ui.Signal[generalOptions]
	audioError           *ui.Signal[string]
	listSources          func(context.Context) ([]capture.Source, error)
	listDevices          func() (meeting.Devices, error)
	enrollVoice          func(context.Context, string, <-chan struct{}, func(meeting.EnrollProgress)) (*voice.Profile, error)
	file                 string
	name, input, errText *ui.Signal[string]
	invitation           *ui.Signal[string]
	updates              *updates
	micOn, busy, inCall  *ui.Signal[bool]
	state                *ui.Signal[*meeting.State]
	session              *meeting.Session
	cancel               context.CancelFunc
	started              time.Time
	now                  *ui.Signal[time.Time]
}

func newApp(p preferences, file string) *app {
	return &app{
		levels: p.Levels, audio: ui.NewSignal(p.audio(false)),
		enrollVoice: meeting.EnrollVoice,
		general:     ui.NewSignal(p.General), audioError: ui.NewSignal(""), listDevices: meeting.ListDevices, listSources: capture.Sources,
		file: file, name: ui.NewSignal(p.Name), input: ui.NewSignal(""), invitation: ui.NewSignal(""),
		errText: ui.NewSignal(""), settings: ui.NewSignal(""), micOn: ui.NewSignal(p.General.StartUnmuted),
		busy: ui.NewSignal(false), inCall: ui.NewSignal(false), state: ui.NewSignal(&meeting.State{}),
		now: ui.NewSignal(time.Now()),
	}
}

func (a *app) preferences() preferences {
	audio := a.audio.Peek()
	return preferences{
		Name: strings.TrimSpace(a.name.Peek()), General: a.general.Peek(), Levels: a.levels,
		Microphone: audio.Microphone, Speaker: audio.Speaker, NoiseDisabled: audio.NoiseDisabled,
		Voice: audio.Voice, VoiceEnabled: audio.VoiceEnabled, VoiceGPU: audio.VoiceGPU, VoiceSSM: audio.VoiceSSM,
	}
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
	// Replace old settings, which may have broader permissions, with a
	// private file. A failed write must leave the previous profile intact.
	f, err := os.CreateTemp(filepath.Dir(a.file), ".settings-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(data)
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), a.file)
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

func (a *app) receiveInvite(raw string) {
	// Never switch an active call or queue an unexpected join after leaving.
	if a.session == nil && !a.busy.Peek() && !a.inCall.Peek() {
		a.invitation.Set(raw)
	}
}

func (a *app) joinInvitation(raw, _ string) {
	if raw == "" {
		return
	}
	a.invitation.Set("")
	invite, err := meeting.ParseInviteURL(raw)
	if err != nil {
		a.errText.Set(err.Error())
		return
	}
	if !relay.ValidName(strings.TrimSpace(a.name.Peek())) {
		a.name.Set("访客")
	}
	// An external link never authorizes a live microphone, even if the
	// user normally joins unmuted. This does not change their preference.
	a.micOn.Set(false)
	a.input.Set(invite.Code)
	a.connect(false)
}

func (a *app) connect(create bool) {
	if a.session != nil || a.settings.Peek() != "" {
		return
	}
	config := meeting.Config{Create: create, Name: a.name.Peek(), Input: a.input.Peek(), Server: a.endpoint, MicOn: a.micOn.Peek(), Audio: a.audio.Peek()}
	if _, err := config.Resolve(); err != nil {
		a.errText.Set(err.Error())
		return
	}
	a.errText.Set("")
	a.busy.Set(true)
	ctx, cancel := context.WithCancel(context.Background())
	session := meeting.New()
	session.SetLevels(a.levels)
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
	a.viewContext = c
	theme := *ui.DarkTheme()
	theme.Background, theme.Surface, theme.Border = dark, raised, line
	theme.SurfaceHover, theme.SurfacePressed = hover, tile
	theme.Inverse, theme.InverseText = hover, foreground
	theme.MenuHighlight, theme.MenuHighlightText = hover, white
	theme.Accent, theme.AccentText = highlight, onPrimary
	theme.AccentHover, theme.AccentPressed, theme.Focus = highlight, highlight, highlight
	theme.Selection, theme.Success, theme.Danger = secondaryContainer, mint, danger
	theme.Text, theme.TextMuted = foreground, light
	theme.Font = "Inter, Segoe UI, Noto Sans CJK SC, Microsoft YaHei UI, sans-serif"
	theme.FontSize = 15
	c.SetTheme(&theme)
	var tick func()
	var stop func()
	tick = func() {
		a.now.Set(time.Now())
		if a.updates != nil {
			a.updateTick()
		}
		stop = c.After(time.Second, tick)
	}
	stop = c.After(time.Second, tick)
	ui.OnCleanup(func() { stop(); a.stop() })
	ui.Show(a.inCall, a.roomView, a.home)
	ui.DialogFor(a.settings, a.settingsPanel)
	ui.Watch(func() string {
		if a.settings.Get() != "" {
			return ""
		}
		return a.invitation.Get()
	}, a.joinInvitation)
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
