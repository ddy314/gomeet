package meeting

import (
	"context"

	"github.com/ddy314/gomeet/internal/loopback"
	"github.com/pion/opus"
	"github.com/pion/webrtc/v4/pkg/media"
)

// The audio source excludes this process before capture. Never fall back
// to a microphone or full endpoint monitor if process exclusion failed.
func (r *room) startSound(share *publisher) {
	ctx, stop := context.WithCancel(share.ctx)
	share.sound = false
	r.stopLoop = stop
	r.soundGeneration.Add(1)
	r.soundSharing = true
	go func() {
		err := r.streamComputer(ctx, r.session.loopback)
		if ctx.Err() != nil {
			return
		}
		r.session.enqueue(func(r *room) error {
			if ctx.Err() != nil || r.sources[screen] != share || !r.soundSharing {
				return nil
			}
			r.stopSound()
			r.videoWarning = "电脑声音共享已停止，仍在共享画面。"
			if err != nil {
				r.videoWarning = loopback.Hint(err) + "。画面仍在共享。"
			}
			return r.announce()
		})
	}()
}

func (r *room) stopSound() {
	if v := r.sources[screen]; v != nil {
		v.sound = false // revoke consent even while waiting for the portal
	}
	if r.stopLoop != nil {
		r.soundMu.Lock()
		r.stopLoop()
		r.stopLoop = nil
		r.soundMu.Unlock()
	}
	if r.soundSharing {
		r.soundGeneration.Add(1)
	}
	r.soundSharing = false
}

func (r *room) streamComputer(ctx context.Context, capture loopback.Capture) error {
	encoder, err := opus.NewEncoder(opus.WithApplication(opus.ApplicationAudio), opus.WithBitrate(80000))
	if err != nil {
		return err
	}
	var pcm [frameSize]float32
	var packet [1276]byte
	used := 0
	return capture(ctx, func(samples []float32) {
		for len(samples) > 0 && ctx.Err() == nil {
			n := copy(pcm[used:], samples)
			used += n
			samples = samples[n:]
			if used != frameSize {
				continue
			}
			used = 0
			n, err := encoder.EncodeFloat32(pcm[:], packet[:])
			if err == nil {
				// Finish or discard this sample before a new share can start.
				r.soundMu.Lock()
				if ctx.Err() == nil {
					_ = r.sound.WriteSample(media.Sample{Data: packet[:n], Duration: frameTime})
				}
				r.soundMu.Unlock()
			}
		}
	})
}

// ShareSound changes the loopback stream only. The microphone and its mute
// state remain under the user's independent control.
func (s *Session) ShareSound(enabled bool) {
	s.enqueue(func(r *room) error {
		v := r.sources[screen]
		if v == nil {
			return nil
		}
		if !enabled {
			v.sound = false
		}
		if !v.live.Load() || r.soundSharing == enabled {
			return nil
		}
		if enabled && r.audio.Disabled {
			r.videoWarning = "请先启用电脑音频，再共享声音。"
			return nil
		}
		r.videoWarning = ""
		if enabled {
			r.startSound(v)
		} else {
			r.stopSound()
		}
		return r.announce()
	})
}
