package meeting

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"time"

	"github.com/ddy314/gomeet/internal/relay"
	"github.com/pion/ice/v4"
	"github.com/pion/interceptor"
	"github.com/pion/webrtc/v4"
)

var voiceCodec = webrtc.RTPCodecCapability{
	MimeType: webrtc.MimeTypeOpus, ClockRate: sampleRate, Channels: 2,
	SDPFmtpLine: "minptime=10;useinbandfec=1",
}

type signal struct {
	ScreenDetails bool                       `json:"screenStats2,omitempty"`
	ScreenStats   bool                       `json:"screenStats1,omitempty"`
	VideoRepair   bool                       `json:"videoRepair4,omitempty"`
	Adaptive      bool                       `json:"adaptive3,omitempty"`
	VoiceRepair   bool                       `json:"voiceRepair,omitempty"`
	VideoSync     bool                       `json:"videoSync,omitempty"`
	Video         *videoStatus               `json:"video,omitempty"`
	Description   *webrtc.SessionDescription `json:"description,omitempty"`
	Candidate     *webrtc.ICECandidateInit   `json:"candidate,omitempty"`
}

type peer struct {
	Member
	diagnostics  linkMeter
	voice        voicePath
	net          mediaPath
	updates      videoUpdates
	screenID     atomic.Uint32
	ctx          context.Context
	video        [2]atomic.Pointer[Picture]
	computer     atomic.Pointer[speaker]
	stopComputer context.CancelFunc
	play         func(context.Context, *speaker)
	ordered      bool
	pc           *webrtc.PeerConnection
	link         *roomLink
	cancel       context.CancelFunc
	meter        meter
	lastDecoded  atomic.Int64
	unmutedAt    time.Time
	pending      []webrtc.ICECandidateInit
	offerer      bool
	joined       time.Time
	failed       bool
}

func newAPI(settings webrtc.SettingEngine) (*webrtc.API, error) {
	var codecs webrtc.MediaEngine
	err := codecs.RegisterCodec(webrtc.RTPCodecParameters{RTPCodecCapability: voiceCodec, PayloadType: 111}, webrtc.RTPCodecTypeAudio)
	if err != nil {
		return nil, err
	}
	if err := codecs.RegisterCodec(webrtc.RTPCodecParameters{RTPCodecCapability: videoCodec, PayloadType: videoPT}, webrtc.RTPCodecTypeVideo); err != nil {
		return nil, err
	}
	// A cancelled encoder leaves intentional gaps. Pion video NACKs would
	// reinsert those obsolete packets after the next IDR. Video repair is
	// handled before depacketization, and speech has its own bounded retries.
	var registry interceptor.Registry
	if err := webrtc.ConfigureRTCPReports(&registry); err != nil {
		return nil, err
	}
	return webrtc.NewAPI(webrtc.WithSettingEngine(settings), webrtc.WithMediaEngine(&codecs), webrtc.WithInterceptorRegistry(&registry)), nil
}

// A newcomer offers to each existing member. Existing members only answer,
// so no two peers race to create an offer for the same connection.
func (r *room) add(m Member, offerer bool) error {
	if m.ID == "" || m.ID == r.me.ID || r.peers[m.ID] != nil || len(r.peers) >= MaxMembers-1 || !relay.ValidName(m.Name) {
		return errors.New("会议成员信息无效")
	}
	ctx, cancel := context.WithCancel(r.ctx)
	var soundID atomic.Uint32
	p := &peer{ctx: ctx, Member: m, cancel: cancel, offerer: offerer, joined: time.Now(), play: r.session.play, ordered: r.me.TCP || m.TCP}
	link := newRoomLink(offerer, r.packetWriter(ctx, m.ID, &soundID, !r.me.TCP || !m.TCP, p))
	var settings webrtc.SettingEngine
	settings.SetICEUDPMux(link)
	settings.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	settings.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	api, err := newAPI(settings)
	if err != nil {
		cancel()
		link.Close()
		return err
	}
	pc, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		cancel()
		link.Close()
		return err
	}
	p.pc, p.link = pc, link
	r.peers[m.ID] = p
	r.rebalance()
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
		if t.Codec().MimeType == webrtc.MimeTypeH264 {
			switch t.ID() {
			case "screen":
				readVideo(t, &p.video[screen], &p.net.rx[screen].needIDR)
			case "camera":
				readVideo(t, &p.video[camera], &p.net.rx[camera].needIDR)
			}
			return
		}
		if t.Codec().MimeType != webrtc.MimeTypeOpus {
			return
		}
		if t.ID() == "computer" {
			// Drain the reusable track even when no sharing session is active.
			for {
				packet, err := readAudioRTP(ctx, t)
				if err != nil {
					return
				}
				if s := p.computer.Load(); s != nil {
					s.pushPacket(packet)
				}
			}
		}
		s := newSpeaker(ctx, &p.meter, p.ordered)
		s.lastDecoded = &p.lastDecoded
		if p.net.enabled.Load() {
			s.estimate = &p.net.cushion
		}
		go s.receive(t)
		r.session.play(ctx, s)
	})
	for _, track := range []webrtc.TrackLocal{r.track, r.sound, r.video[camera].track, r.video[screen].track} {
		sender, err := pc.AddTrack(peerTrack(track))
		if err != nil {
			return err
		}
		if track == r.sound || track == r.video[screen].track {
			if enc := sender.GetParameters().Encodings; len(enc) > 0 {
				if track == r.sound {
					soundID.Store(uint32(enc[0].SSRC))
				} else {
					p.screenID.Store(uint32(enc[0].SSRC))
				}
			}
		}
		go func() {
			buf := make([]byte, 1500)
			for {
				if _, _, err := sender.Read(buf); err != nil {
					return
				}
			}
		}()
	}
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
	return r.send(toPeer(p.ID, signal{Description: &desc, Video: r.videoStatus(), VoiceRepair: true, VideoSync: true, Adaptive: true, VideoRepair: true, ScreenStats: true, ScreenDetails: true}))
}

func (r *room) negotiate(p *peer, data json.RawMessage) error {
	var s signal
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}
	if s.Video != nil && p.updates.received == 0 {
		p.setVideo(s.Video)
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
	p.diagnostics.enabled = s.ScreenStats
	p.diagnostics.details = s.ScreenStats && s.ScreenDetails
	p.voice.enabled.Store(s.VoiceRepair)
	p.net.repair.Store(s.VideoRepair)
	p.net.enabled.Store(s.Adaptive && s.VoiceRepair && !p.ordered)
	if p.net.enabled.Load() {
		p.voice.tx.protect(2, time.Now())
	}
	p.updates.enabled = s.VideoSync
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

// Replacing the decoder drops pending jitter and mixer data on stop.
func (p *peer) setComputer(active bool) {
	if active == (p.computer.Load() != nil) {
		return
	}
	if !active {
		p.computer.Store(nil)
		p.stopComputer()
		p.stopComputer = nil
		return
	}
	ctx, cancel := context.WithCancel(p.ctx)
	p.stopComputer = cancel
	s := newSpeaker(ctx, &meter{}, p.ordered)
	s.computerSound = true
	p.computer.Store(s)
	go p.play(ctx, s)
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

// Digital silence still decodes. A missing frame clock is independent of
// the speech meter and should never be confused with a quiet participant.
func (p *peer) audioStalled(now time.Time, connected bool) bool {
	if !connected || p.Muted {
		p.unmutedAt = time.Time{}
		return false
	}
	if p.unmutedAt.IsZero() {
		p.unmutedAt = now
	}
	return now.Sub(p.unmutedAt) > 4*time.Second && now.UnixMilli()-p.lastDecoded.Load() > 4000
}
