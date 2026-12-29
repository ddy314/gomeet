// Package meeting owns room membership, Pion connections and audio devices.
// A single goroutine processes room events and publishes immutable snapshots.
package meeting

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/egoist/mygo/plugins/audiocapture"
	"github.com/pion/webrtc/v4"
)

const (
	Connected   = "已连接"
	Failed      = "连接失败"
	Relayed     = "中继已连接"
	RelayFailed = "中继失败"
	NeedsUpdate = "对方需更新"
)

type Participant struct {
	Member
	Speaking bool
	Status   string
}

type State struct {
	Invite  Invite
	Self    Participant
	Others  []Participant
	Warning string
	Hosting bool
}

type Session struct {
	commands chan func(*room) error
	done     chan struct{}
	backend  audiocapture.Backend
	play     func(context.Context, *speaker)
}

func New() *Session {
	return &Session{commands: make(chan func(*room) error, 16), done: make(chan struct{})}
}

// Keep changes ordered. Coalescing disable + enable into a single event
// could leave an active microphone transmitting after re-enabling sound.
func (s *Session) enqueue(fn func(*room) error) {
	select {
	case s.commands <- fn:
	case <-s.done:
	}
}

func (s *Session) ToggleMic() { s.enqueue((*room).toggleMic) }

func (s *Session) SetPreferRelay(on bool) {
	s.enqueue(func(r *room) error {
		r.preferRelay = on
		return nil
	})
}

func (s *Session) SetAudio(opts Audio) {
	s.enqueue(func(r *room) error { return r.changeAudio(opts) })
}

type room struct {
	audio       Audio
	mixer       mixer
	ctx         context.Context
	session     *Session
	notify      func(State)
	invite      Invite
	hosting     bool
	conn        *websocket.Conn
	api         *webrtc.API
	rtc         webrtc.Configuration
	track       *webrtc.TrackLocalStaticSample
	outgoing    chan message
	media       chan message
	preferRelay bool
	me          Member
	mic         *microphone
	warning     string
	peers       map[string]*peer
	last        State
}

func (s *Session) Run(parent context.Context, c Config, notify func(State)) error {
	defer close(s.done)
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	invite, err := c.Resolve()
	if err != nil {
		return err
	}
	hosting := invite.Server == ""
	if hosting {
		server, stop, err := host(ctx, localAddr(), invite.Code)
		if err != nil {
			return errors.New("无法在本机创建会议，请检查网络设置")
		}
		defer stop()
		invite.Server = server
	}
	conn, welcome, err := dial(ctx, invite, c)
	if err != nil {
		return err
	}
	defer conn.CloseNow()
	api, err := newAPI(invite.Local(), nil)
	if err != nil {
		return err
	}
	track, err := webrtc.NewTrackLocalStaticSample(voiceCodec, "voice", "gomeet")
	if err != nil {
		return err
	}
	r := &room{
		ctx: ctx, session: s, audio: c.Audio, notify: notify, invite: invite, hosting: hosting, conn: conn, api: api, track: track,
		outgoing: make(chan message, 128), media: make(chan message, 16), preferRelay: c.PreferRelay, me: welcome.Member, peers: make(map[string]*peer),
	}
	if s.play == nil {
		r.mixer.wake = make(chan struct{}, 1)
		s.play = r.mixer.play
	}
	defer r.mixer.close()
	if !invite.Local() {
		r.rtc.ICEServers = []webrtc.ICEServer{{URLs: []string{"stun:stun.cloudflare.com:3478", "stun:stun.l.google.com:19302"}}}
	}
	defer func() {
		cancel()
		if r.mic != nil {
			r.mic.close()
		}
		for _, p := range r.peers {
			p.close()
		}
	}()
	for _, m := range welcome.Peers {
		if err := r.add(m, true); err != nil {
			return err
		}
	}
	if c.MicOn && !c.Audio.Disabled {
		if err := r.toggleMic(); err != nil {
			return errors.New("会议连接异常，请重新加入")
		}
	}
	r.publish()
	return r.loop()
}

func (r *room) send(msg message) error { return write(r.ctx, r.conn, msg) }

func (r *room) publish() {
	state := State{Invite: r.invite, Self: Participant{Member: r.me}, Hosting: r.hosting, Warning: r.warning}
	state.Self.Muted = r.mic == nil
	state.Self.Speaking = r.mic != nil && r.mic.meter.active()
	for _, p := range r.peers {
		state.Others = append(state.Others, Participant{p.Member, !p.Muted && p.meter.active(), p.status()})
	}
	slices.SortFunc(state.Others, func(a, b Participant) int { return strings.Compare(a.ID, b.ID) })
	r.mixer.update(r.audio)
	if state.Warning == "" && r.mixer.failed {
		state.Warning = "扬声器不可用，请在麦克风旁的菜单中重新选择播放设备"
	}
	if state.Self != r.last.Self || state.Warning != r.last.Warning || !slices.Equal(state.Others, r.last.Others) {
		r.last = state
		r.notify(state)
	}
}

func (r *room) changeAudio(next Audio) error {
	prev := r.audio
	r.audio = next
	if prev.Speaker != next.Speaker || r.mixer.failed {
		r.mixer.close()
	}
	if prev.Microphone != next.Microphone || next.Disabled {
		r.warning = ""
	}
	if r.mic != nil && (next.Disabled || next.Microphone != prev.Microphone) {
		r.mic.close()
		r.mic = nil
		if next.Disabled {
			return r.send(message{Type: "mute", Muted: true})
		}
		return r.toggleMic()
	}
	return nil
}

func (r *room) toggleMic() error {
	if r.audio.Disabled {
		return nil
	}
	r.warning = ""
	if r.mic != nil {
		r.mic.close()
		r.mic = nil
	} else {
		mic, err := startMic(r.ctx, r.session.backend, r.audio.Microphone, r.track)
		if err != nil {
			r.warning = "无法打开麦克风，请检查系统权限或重新选择输入设备"
			return r.send(message{Type: "mute", Muted: true})
		}
		r.mic = mic
	}
	return r.send(message{Type: "mute", Muted: r.mic == nil})
}

func (r *room) handle(msg message) error {
	switch msg.Type {
	case "join":
		return r.add(msg.Member, false)
	case "leave":
		if p := r.peers[msg.From]; p != nil {
			p.close()
			delete(r.peers, msg.From)
		}
	case "mute":
		if p := r.peers[msg.From]; p != nil {
			p.Muted = msg.Muted
		}
	case "signal":
		if p := r.peers[msg.From]; p != nil {
			if err := r.negotiate(p, msg.Data); err != nil {
				current := r.peers[msg.From]
				current.failed = true
				current.close()
			}
		}
	}
	return nil
}

func (r *room) loop() error {
	incoming := make(chan message, 64)
	go func() {
		defer close(incoming)
		for {
			var msg message
			if err := wsjson.Read(r.ctx, r.conn, &msg); err != nil {
				return
			}
			select {
			case incoming <- msg:
			case <-r.ctx.Done():
				return
			}
		}
	}()
	// The reader must stay alive to process WebSocket pongs.
	go func() {
		ticker := time.NewTicker(25 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-r.ctx.Done():
				return
			case <-ticker.C:
				ctx, cancel := context.WithTimeout(r.ctx, 8*time.Second)
				err := r.conn.Ping(ctx)
				cancel()
				if err != nil {
					r.conn.CloseNow()
					return
				}
			}
		}
	}()
	ticker := time.NewTicker(120 * time.Millisecond)
	defer ticker.Stop()
	for {
		var stopped <-chan error
		if r.mic != nil {
			stopped = r.mic.done
		}
		var err error
		select {
		case <-r.ctx.Done():
			return nil
		case now := <-ticker.C:
			err = r.checkConnections(now)
		case msg := <-r.media:
			if p := r.peers[msg.To]; p != nil && p.link != nil {
				if r.send(msg) != nil {
					return errors.New("中继连接已断开，请重新加入")
				}
			}
			continue
		case <-stopped:
			err = r.toggleMic()
			r.warning = "麦克风已断开，请检查后重新打开"
		case cmd := <-r.session.commands:
			err = cmd(r)
		case <-r.mixer.wake:
		case msg := <-r.outgoing:
			err = r.send(msg)
		case msg, ok := <-incoming:
			if !ok {
				return errors.New("会议已结束或信令连接中断，请重新加入")
			}
			err = r.handle(msg)
			// Signal frames may carry 50 packets per second per peer. The
			// regular ticker publishes transport state and speaking changes.
			if msg.Type == "signal" && err == nil {
				continue
			}
		}
		if err != nil {
			return errors.New("会议连接异常，请重新加入")
		}
		r.publish()
	}
}
