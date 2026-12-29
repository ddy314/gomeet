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
	"github.com/egoist/mygo/audio"
	"github.com/egoist/mygo/plugins/audiocapture"
	"github.com/pion/webrtc/v4"
)

const (
	Connected = "已连接"
	Failed    = "直连失败"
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
	toggle  chan struct{}
	backend audiocapture.Backend
	play    func(context.Context, *speaker)
}

func New() *Session { return &Session{toggle: make(chan struct{}, 1), play: play} }
func (s *Session) ToggleMic() {
	select {
	case s.toggle <- struct{}{}:
	default:
	}
}

type room struct {
	ctx      context.Context
	session  *Session
	notify   func(State)
	invite   Invite
	hosting  bool
	conn     *websocket.Conn
	api      *webrtc.API
	rtc      webrtc.Configuration
	track    *webrtc.TrackLocalStaticSample
	outgoing chan message
	me       Member
	mic      *microphone
	warning  string
	peers    map[string]*peer
	last     State
}

func (s *Session) Run(parent context.Context, c Config, notify func(State)) error {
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
	api, err := newAPI(invite.Local())
	if err != nil {
		return err
	}
	track, err := webrtc.NewTrackLocalStaticSample(voiceCodec, "voice", "gomeet")
	if err != nil {
		return err
	}
	r := &room{
		ctx: ctx, session: s, notify: notify, invite: invite, hosting: hosting, conn: conn, api: api, track: track,
		outgoing: make(chan message, 128), me: welcome.Member, peers: make(map[string]*peer),
	}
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
	r.publish()
	if c.MicOn {
		s.ToggleMic()
	}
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
	if state.Warning == "" && len(state.Others) > 0 && audio.Err() != nil {
		state.Warning = "无法播放声音，请检查系统默认输出设备"
	}
	if state.Self != r.last.Self || state.Warning != r.last.Warning || !slices.Equal(state.Others, r.last.Others) {
		r.last = state
		r.notify(state)
	}
}

func (r *room) toggleMic() error {
	r.warning = ""
	if r.mic != nil {
		r.mic.close()
		r.mic = nil
	} else {
		mic, err := startMic(r.ctx, r.session.backend, r.track)
		if err != nil {
			r.warning = "无法打开麦克风，请检查系统权限和默认输入设备，再试一次"
			return nil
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
		if p := r.peers[msg.From]; p != nil && !p.failed {
			if err := r.negotiate(p, msg.Data); err != nil {
				p.failed = true
				p.close()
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
		case <-ticker.C:
		case <-stopped:
			err = r.toggleMic()
			r.warning = "麦克风已断开，请检查后重新打开"
		case <-r.session.toggle:
			err = r.toggleMic()
		case msg := <-r.outgoing:
			err = r.send(msg)
		case msg, ok := <-incoming:
			if !ok {
				return errors.New("会议已结束或信令连接中断，请重新加入")
			}
			err = r.handle(msg)
		}
		if err != nil {
			return errors.New("会议连接异常，请重新加入")
		}
		r.publish()
	}
}
