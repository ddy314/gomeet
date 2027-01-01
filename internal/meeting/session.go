// Package meeting owns room membership, Pion connections and audio devices.
// A single goroutine processes room events and publishes immutable snapshots.
package meeting

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ddy314/gomeet/internal/loopback"
	"github.com/ddy314/gomeet/internal/relay"
	"github.com/ddy314/gomeet/internal/vcodec"
	"github.com/egoist/mygo/plugins/audiocapture"
	"github.com/pion/webrtc/v4"
)

const (
	Connected = "已连接"
	Failed    = "连接失败"
)

type Participant struct {
	Member
	Speaking      bool
	Status        string
	Link          LinkStats
	Camera        *Picture
	Screen        *Picture
	ScreenStats   ScreenStats // local encoder only
	ComputerSound bool
	ScreenPending bool
}

type State struct {
	Invite  Invite
	Self    Participant
	Others  []Participant
	Warning string
}

type Session struct {
	commands   chan func(*room) error
	done       chan struct{}
	backend    audiocapture.Backend
	input      gain
	mixer      mixer
	play       func(context.Context, *speaker)
	capture    screenInput
	encode     encoderFunc
	loopback   loopback.Capture
	writeMedia func(*relay.Conn, message) error
}

func New() *Session {
	return &Session{writeMedia: (*relay.Conn).Send, encode: vcodec.Encode, loopback: loopback.Stream, commands: make(chan func(*room) error, 16), done: make(chan struct{})}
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

func (s *Session) SetAudio(opts Audio) {
	s.enqueue(func(r *room) error { return r.changeAudio(opts) })
}

type room struct {
	audio           Audio
	mixer           *mixer
	ctx             context.Context
	session         *Session
	notify          func(State)
	invite          Invite
	conn            *relay.Conn
	track           *webrtc.TrackLocalStaticSample
	sound           *webrtc.TrackLocalStaticSample
	soundSharing    bool
	soundMu         sync.Mutex
	soundBatch      atomic.Int32
	soundGeneration atomic.Uint32
	stopLoop        context.CancelFunc
	video           [2]videoTrack
	sources         [2]*publisher
	videoWarning    string
	vq              videoQueue
	control         congestion
	outgoing        chan message
	media           chan queuedMedia
	repairs         chan queuedMedia
	me              Member
	mic             *microphone
	micEpoch        atomic.Uint64
	lastMicRecovery time.Time
	warning         string
	peers           map[string]*peer
	last            State
}

func (s *Session) Run(parent context.Context, c Config, notify func(State)) error {
	defer close(s.done)
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	invite, err := c.Resolve()
	if err != nil {
		return err
	}
	conn, welcome, err := dial(ctx, invite, c)
	if err != nil {
		return err
	}
	defer conn.Close()
	invite.Code = welcome.Code
	track, err := webrtc.NewTrackLocalStaticSample(voiceCodec, "voice", "gomeet")
	if err != nil {
		return err
	}
	r := &room{
		ctx: ctx, session: s, mixer: &s.mixer, audio: c.Audio, notify: notify, invite: invite, conn: conn, track: track,
		outgoing: make(chan message, 128), media: make(chan queuedMedia, 64), repairs: make(chan queuedMedia, 12), me: welcome.Member, peers: make(map[string]*peer),
	}
	if err := r.prepareVideo(); err != nil {
		return err
	}
	if s.play == nil {
		r.mixer.wake = make(chan struct{}, 1)
		s.play = r.mixer.play
	}
	defer r.mixer.close()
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

func (r *room) send(msg message) error { return r.conn.Send(msg) }

func (r *room) publish() {
	state := State{Invite: r.invite, Self: Participant{Member: r.me}, Warning: r.warning}
	state.Self.Muted = r.mic == nil
	state.Self.Speaking = r.mic != nil && r.mic.meter.active()
	if v := r.sources[camera]; v != nil {
		state.Self.Camera = v.pic
	}
	if v := r.sources[screen]; v != nil {
		state.Self.Screen = v.pic
		state.Self.ScreenPending = !v.live.Load()
		state.Self.ScreenStats = v.screenStats(time.Now())
	}
	state.Self.ComputerSound = r.soundSharing
	if state.Warning == "" {
		state.Warning = r.videoWarning
	}
	for _, p := range r.peers {
		status := p.status()
		if p.audioStalled(time.Now(), status == Connected) && state.Warning == "" && !r.audio.Disabled {
			state.Warning = p.Name + " 的语音数据已中断，请对方检查麦克风或网络。"
		}
		state.Others = append(state.Others, Participant{Member: p.Member, Speaking: !p.Muted && p.meter.active(), Status: status, Link: p.diagnostics.stats, Camera: p.video[camera].Load(), Screen: p.video[screen].Load(), ComputerSound: p.computer.Load() != nil})
	}
	slices.SortFunc(state.Others, func(a, b Participant) int { return strings.Compare(a.ID, b.ID) })
	r.mixer.update(r.audio)
	if state.Warning == "" && r.mixer.failed {
		state.Warning = "扬声器不可用，正在自动重试。也可在麦克风旁的菜单更换设备。"
	}
	if state.Self != r.last.Self || state.Warning != r.last.Warning || !slices.Equal(state.Others, r.last.Others) {
		r.last = state
		r.notify(state)
	}
}

func (r *room) changeAudio(next Audio) error {
	prev := r.audio
	r.audio = next
	wasSharing := r.soundSharing
	if next.Disabled {
		r.stopSound()
	}
	if r.mic != nil {
		r.mic.configure(next)
	}
	if prev.Speaker != next.Speaker || r.mixer.failed {
		r.mixer.close()
	}
	if prev.Microphone != next.Microphone || next.Disabled {
		r.warning = ""
	}
	if r.mic != nil && (next.Disabled || next.Microphone != prev.Microphone) {
		r.closeMic()
		if next.Disabled {
			if err := r.send(message{Type: "mute", Muted: true}); err != nil {
				return err
			}
		} else {
			return r.toggleMic()
		}
	}
	if next.Disabled && wasSharing {
		return r.announce()
	}
	return nil
}

func (r *room) closeMic() {
	r.mic.close()
	r.mic = nil
	r.micEpoch.Add(1)
}

// A stalled backend may still have a valid device. Try opening it once,
// only while the user still has an open microphone. Repeated stalls,
// hot-unplug and explicit mute never cause an automatic unmute.
func (r *room) micEnded(cause error) error {
	r.closeMic()
	if errors.Is(cause, io.ErrNoProgress) && !r.audio.Disabled && time.Since(r.lastMicRecovery) > 30*time.Second {
		r.lastMicRecovery = time.Now()
		return r.toggleMic()
	}
	r.warning = "麦克风已断开，请检查后重新打开"
	return r.send(message{Type: "mute", Muted: true})
}

func (r *room) toggleMic() error {
	if r.audio.Disabled {
		return nil
	}
	r.warning = ""
	if r.mic != nil {
		r.closeMic()
	} else {
		r.micEpoch.Add(1)
		mic, err := startMic(r.ctx, r.session.backend, r.audio, r.track, &r.session.input, &r.mixer.echo)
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
	case "ping":
		return r.send(message{Type: "pong"})
	case "join":
		return r.add(msg.Member, false)
	case "leave":
		if p := r.peers[msg.From]; p != nil {
			p.close()
			delete(r.peers, msg.From)
			r.rebalance()
		}
	case "mute":
		if p := r.peers[msg.From]; p != nil {
			p.Muted = msg.Muted
			if p.Muted {
				// Live datagrams from a quick unmute can arrive ahead of
				// the ordered mute signal. Never advance past their epoch.
				p.voice.rx = incomingVoice{epoch: p.voice.rx.epoch}
			}
		}
	case "media":
		if p := r.peers[msg.From]; p != nil && !p.failed && p.link != nil && len(msg.Packet) > 0 && len(msg.Packet) <= relay.MaxPacket {
			if r.receiveVideoRequest(p, msg.Packet, time.Now()) || r.receiveVideoUpdate(p, msg.Packet) {
				return nil
			}
			r.receiveMedia(p, msg.Packet)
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
	incoming := r.conn.Events(r.ctx)
	go r.sendMedia(r.media)
	go r.sendMedia(r.repairs)
	go r.sendMedia(r.vq.retries) // A blocked retry must not hold up live speech.
	repairTick := time.NewTicker(10 * time.Millisecond)
	defer repairTick.Stop()
	ticker := time.NewTicker(120 * time.Millisecond)
	defer ticker.Stop()
	for {
		var stopped <-chan error
		if r.mic != nil {
			stopped = r.mic.done
		}
		var err error
		// Never let a full audio queue starve stop, mute or leave.
		select {
		case <-r.ctx.Done():
			return nil
		case cmd := <-r.session.commands:
			if cmd(r) != nil {
				return errors.New("会议连接异常，请重新加入")
			}
			r.publish()
			continue
		default:
		}
		select {
		case <-r.ctx.Done():
			return nil
		case now := <-repairTick.C:
			r.checkSpeech(now)
			r.checkPaths(now)
			continue
		case now := <-ticker.C:
			r.sampleLinks(time.Now())
			for _, p := range r.peers {
				if !p.failed && p.updates.pending != nil && !now.Before(p.updates.retry) {
					r.sendVideoUpdate(p, now)
				}
			}
		case cause := <-stopped:
			err = r.micEnded(cause)
		case cmd := <-r.session.commands:
			err = cmd(r)
		case <-r.mixer.wake:
		case msg := <-r.outgoing:
			err = r.send(msg)
		case msg, ok := <-incoming:
			if !ok {
				return errors.New("与会议服务的连接已中断，请重新加入")
			}
			err = r.handle(msg)
			if msg.Type == "media" && err == nil {
				continue
			}
		}
		if err != nil {
			return errors.New("会议连接异常，请重新加入")
		}
		r.publish()
	}
}
