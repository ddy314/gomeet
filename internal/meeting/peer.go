package meeting

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/webrtc/v4"
)

var voiceCodec = webrtc.RTPCodecCapability{
	MimeType: webrtc.MimeTypeOpus, ClockRate: sampleRate, Channels: 2,
	SDPFmtpLine: "minptime=10;useinbandfec=1",
}

type signal struct {
	CanRelay     bool                       `json:"canRelay,omitempty"`
	PreferRelay  bool                       `json:"preferRelay,omitempty"`
	RequestRelay bool                       `json:"requestRelay,omitempty"`
	Relay        bool                       `json:"relay,omitempty"`
	Packet       []byte                     `json:"packet,omitempty"`
	Description  *webrtc.SessionDescription `json:"description,omitempty"`
	Candidate    *webrtc.ICECandidateInit   `json:"candidate,omitempty"`
}

type peer struct {
	Member
	pc            *webrtc.PeerConnection
	cancel        context.CancelFunc
	meter         meter
	pending       []webrtc.ICECandidateInit
	offerer       bool
	lastConnected time.Time
	link          *relayLink
	canRelay      bool
	preferRelay   bool
	requested     bool
	remoteSet     bool
	failed        bool
}

func newAPI(local bool, link *relayLink) (*webrtc.API, error) {
	var settings webrtc.SettingEngine
	if link != nil {
		settings.SetICEUDPMux(link)
		settings.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
		settings.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	} else if local {
		settings.SetIncludeLoopbackCandidate(true)
		settings.SetIPFilter(func(ip net.IP) bool { return ip.IsPrivate() || ip.IsLoopback() })
	}
	return voiceAPI(settings)
}

func voiceAPI(settings webrtc.SettingEngine) (*webrtc.API, error) {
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
	return r.openPeer(m, offerer, false)
}

func (r *room) openPeer(m Member, offerer, relay bool) error {
	api, rtc := r.api, r.rtc
	var link *relayLink
	if relay {
		link = newRelay(offerer, func(packet []byte) {
			// WebSocket back pressure must not stall the shared microphone or
			// other peers. Drop late packets like a full UDP send buffer.
			select {
			case r.media <- toPeer(m.ID, signal{Relay: true, Packet: packet}):
			default:
			}
		})
		var err error
		api, err = newAPI(false, link)
		if err != nil {
			return err
		}
		rtc = webrtc.Configuration{}
	}
	pc, err := api.NewPeerConnection(rtc)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(r.ctx)
	p := &peer{Member: m, pc: pc, cancel: cancel, offerer: offerer, lastConnected: time.Now(), link: link}
	r.peers[m.ID] = p
	pc.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c == nil {
			return
		}
		ice := c.ToJSON()
		select {
		case r.outgoing <- toPeer(m.ID, signal{Candidate: &ice, Relay: relay}):
		case <-ctx.Done():
		}
	})
	pc.OnTrack(func(t *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		if t.Codec().MimeType != webrtc.MimeTypeOpus {
			return
		}
		s := newSpeaker(ctx, &p.meter)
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
	return r.send(toPeer(p.ID, signal{Description: &desc, CanRelay: true, PreferRelay: r.preferRelay, Relay: p.link != nil}))
}

func (r *room) negotiate(p *peer, data json.RawMessage) error {
	var s signal
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}
	if s.RequestRelay {
		if p.offerer && p.canRelay && p.link == nil {
			return r.switchToRelay(p)
		}
		return nil
	}
	if s.Relay && p.link == nil {
		if p.offerer || !p.canRelay || s.Description == nil || s.Description.Type != webrtc.SDPTypeOffer {
			return nil
		}
		if err := r.switchToRelay(p); err != nil {
			return err
		}
		p = r.peers[p.ID]
	}
	// Late direct candidates and packets cannot enter the new connection.
	if s.Relay != (p.link != nil) {
		return nil
	}
	if len(s.Packet) != 0 {
		if p.link != nil && len(s.Packet) <= maxRelayPacket {
			_, _ = p.link.incoming.Write(s.Packet, nil)
		}
		return nil
	}
	if p.failed {
		return nil
	}
	pc := p.pc
	if s.Candidate != nil {
		if p.remoteSet {
			// A single unusable candidate must not kill the other paths.
			_ = pc.AddICECandidate(*s.Candidate)
			return nil
		}
		if len(p.pending) < 64 {
			p.pending = append(p.pending, *s.Candidate)
		}
		return nil
	}
	d := s.Description
	if d == nil || p.remoteSet {
		return nil
	}
	if (p.offerer && d.Type != webrtc.SDPTypeAnswer) || (!p.offerer && d.Type != webrtc.SDPTypeOffer) {
		return errors.New("意外的会话描述")
	}
	if err := pc.SetRemoteDescription(*d); err != nil {
		return err
	}
	p.remoteSet = true
	p.canRelay = s.CanRelay
	p.preferRelay = s.PreferRelay
	for _, candidate := range p.pending {
		_ = pc.AddICECandidate(candidate)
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
	state := p.pc.ConnectionState()
	if !p.failed && state == webrtc.PeerConnectionStateConnected {
		if p.link != nil {
			return Relayed
		}
		return Connected
	}
	if p.failed || state == webrtc.PeerConnectionStateClosed || state == webrtc.PeerConnectionStateFailed || time.Since(p.lastConnected) > 20*time.Second {
		if p.link != nil || p.requested {
			return RelayFailed
		}
		if p.remoteSet && !p.canRelay {
			return NeedsUpdate
		}
		return Failed
	}
	if p.link != nil || p.requested {
		return "正在连接中继"
	}
	if state == webrtc.PeerConnectionStateDisconnected {
		return "连接中断"
	}
	return "连接中"
}
