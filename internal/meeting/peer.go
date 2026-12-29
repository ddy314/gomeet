package meeting

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/webrtc/v4"
)

var voiceCodec = webrtc.RTPCodecCapability{
	MimeType: webrtc.MimeTypeOpus, ClockRate: sampleRate, Channels: 2,
	SDPFmtpLine: "minptime=10;useinbandfec=1",
}

type signal struct {
	Description *webrtc.SessionDescription `json:"description,omitempty"`
	Candidate   *webrtc.ICECandidateInit   `json:"candidate,omitempty"`
}

type peer struct {
	Member
	pc      *webrtc.PeerConnection
	link    *tailLink
	cancel  context.CancelFunc
	meter   meter
	pending []webrtc.ICECandidateInit
	offerer bool
	joined  time.Time
	failed  bool
}

func newAPI(settings webrtc.SettingEngine) (*webrtc.API, error) {
	var codecs webrtc.MediaEngine
	err := codecs.RegisterCodec(webrtc.RTPCodecParameters{RTPCodecCapability: voiceCodec, PayloadType: 111}, webrtc.RTPCodecTypeAudio)
	if err != nil {
		return nil, err
	}
	return webrtc.NewAPI(webrtc.WithSettingEngine(settings), webrtc.WithMediaEngine(&codecs)), nil
}

// A newcomer offers to each existing member. Existing members only answer,
// so no two peers race to create an offer for the same connection.
func (r *room) add(m Member, offerer bool) error {
	if m.ID == "" || m.ID == r.me.ID || r.peers[m.ID] != nil || len(r.peers) >= MaxMembers-1 || !validName(m.Name) {
		return errors.New("会议成员信息无效")
	}
	api := r.api
	var link *tailLink
	if r.invite.Tailnet() {
		link = newTailLink(offerer, func(packet []byte) {
			// Never let a congested tunnel block the microphone or the other peers.
			select {
			case r.media <- message{Type: "tail-media", To: m.ID, Packet: append([]byte(nil), packet...)}:
			default:
			}
		})
		var settings webrtc.SettingEngine
		settings.SetICEUDPMux(link)
		settings.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
		settings.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
		var err error
		api, err = newAPI(settings)
		if err != nil {
			return err
		}
	}
	pc, err := api.NewPeerConnection(r.rtc)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(r.ctx)
	p := &peer{Member: m, pc: pc, link: link, cancel: cancel, offerer: offerer, joined: time.Now()}
	r.peers[m.ID] = p
	pc.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c == nil {
			return
		}
		ice := c.ToJSON()
		select {
		case r.outgoing <- toPeer(m.ID, signal{Candidate: &ice}):
		case <-ctx.Done():
		}
	})
	pc.OnTrack(func(t *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		if t.Codec().MimeType != webrtc.MimeTypeOpus {
			return
		}
		s := newSpeaker(ctx, &p.meter, p.link != nil)
		go s.receive(t)
		r.session.play(ctx, s)
	})
	sender, err := pc.AddTrack(r.track)
	if err != nil {
		return err
	}
	go func() {
		buf := make([]byte, 1500)
		for {
			if _, _, err := sender.Read(buf); err != nil {
				return
			}
		}
	}()
	if offerer {
		desc, err := pc.CreateOffer(nil)
		if err != nil {
			return err
		}
		return r.describe(p, desc)
	}
	return nil
}

func toPeer(id string, s signal) message {
	data, _ := json.Marshal(s)
	return message{Type: "signal", To: id, Data: data}
}

func (r *room) describe(p *peer, desc webrtc.SessionDescription) error {
	if err := p.pc.SetLocalDescription(desc); err != nil {
		return err
	}
	return r.send(toPeer(p.ID, signal{Description: &desc}))
}

func (r *room) negotiate(p *peer, data json.RawMessage) error {
	var s signal
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}
	pc := p.pc
	if s.Candidate != nil {
		if pc.RemoteDescription() != nil {
			return pc.AddICECandidate(*s.Candidate)
		}
		if len(p.pending) < 64 {
			p.pending = append(p.pending, *s.Candidate)
		}
		return nil
	}
	d := s.Description
	if d == nil || pc.RemoteDescription() != nil {
		return nil
	}
	if (p.offerer && d.Type != webrtc.SDPTypeAnswer) || (!p.offerer && d.Type != webrtc.SDPTypeOffer) {
		return errors.New("意外的会话描述")
	}
	if err := pc.SetRemoteDescription(*d); err != nil {
		return err
	}
	for _, candidate := range p.pending {
		if err := pc.AddICECandidate(candidate); err != nil {
			return err
		}
	}
	p.pending = nil
	if p.offerer {
		return nil
	}
	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		return err
	}
	return r.describe(p, answer)
}

func (p *peer) close() {
	p.cancel()
	p.pc.Close()
	if p.link != nil {
		p.link.Close()
	}
}

func (p *peer) status() string {
	if p.failed {
		return Failed
	}
	switch p.pc.ConnectionState() {
	case webrtc.PeerConnectionStateConnected:
		return Connected
	case webrtc.PeerConnectionStateDisconnected:
		return "连接中断"
	case webrtc.PeerConnectionStateClosed, webrtc.PeerConnectionStateFailed:
		return Failed
	}
	if time.Since(p.joined) > 20*time.Second {
		return Failed
	}
	return "连接中"
}
