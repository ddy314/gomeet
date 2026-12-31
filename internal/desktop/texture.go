package desktop

import (
	"github.com/ddy314/gomeet/internal/meeting"
	"github.com/ddy314/gomeet/internal/vcodec"
	"github.com/egoist/mygo/ui"
	"sync"
	"time"
)

// The current picture and the one pending display can be different.
// A pending picture may be replaced without invalidating the UI's frame.
type textureEngine struct {
	mu             sync.Mutex
	closed         bool
	native         textureState
	pending, shown *vcodec.Surface
	picture        ui.VideoPicture
	width, height  int
	fresh          bool
	wake           func()
	stop           func()
	readback       func([]byte) []byte
}

func (p *player) attachTexture(pic *meeting.Picture) {
	view := ui.Current()
	if pic == nil || !canPresent() {
		return
	}
	e := new(textureEngine)
	selected := ui.NewSignal[*ui.VideoPlayer](nil)
	var player *ui.VideoPlayer
	var disposed bool
	// A software window cannot draw a GPU-only picture. If MyGo requests
	// pixels, retire the surface and let the in-window decoder take over.
	fallback := sync.OnceFunc(func() {
		view.Post(func() {
			if !disposed {
				selected.Set(nil)
				player.Close()
			}
		})
	})
	e.readback = func([]byte) []byte { fallback(); return nil }
	publish := func(frame *vcodec.Surface) bool {
		first, ok := e.update(frame)
		if first && ok {
			view.Post(func() {
				if !disposed {
					selected.Set(player)
				}
			})
		}
		return ok
	}
	stop := pic.AttachTexture(publish, fallback)
	if stop == nil {
		return
	}
	e.stop = stop
	player = ui.NewEngineVideoPlayer(e)
	p.texture = selected
	p.geometry = func() (int, int) {
		if selected.Peek() != nil {
			return e.Size()
		}
		return p.bitmap.Size()
	}
	ui.OnCleanup(func() { disposed = true; player.Close() })
}

func (e *textureEngine) update(frame *vcodec.Surface) (bool, bool) {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return false, false
	}
	picture, ok := e.makePicture(frame)
	if !ok {
		e.mu.Unlock()
		return false, false
	}
	first := e.width == 0
	frame.Hold()
	e.pending.Release()
	e.pending = frame
	e.picture = picture
	e.width, e.height, e.fresh = frame.Width, frame.Height, true
	wake := e.wake
	e.mu.Unlock()
	if wake != nil {
		wake()
	}
	return first, true
}
func (e *textureEngine) SetWake(wake func()) { e.mu.Lock(); e.wake = wake; e.mu.Unlock() }
func (e *textureEngine) Frame(time.Time) (ui.VideoPicture, bool, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	fresh := e.fresh
	if fresh {
		e.shown.Release()
		e.shown, e.pending = e.pending, nil
	}
	e.fresh = false
	return e.picture, fresh, e.width != 0
}
func (e *textureEngine) Size() (int, int) { e.mu.Lock(); defer e.mu.Unlock(); return e.width, e.height }
func (e *textureEngine) State() (ui.VideoState, error) {
	if w, _ := e.Size(); w == 0 {
		return ui.VideoLoading, nil
	}
	return ui.VideoReady, nil
}
func (*textureEngine) Interval() time.Duration { return 0 }
func (*textureEngine) Duration() time.Duration { return 0 }
func (*textureEngine) Position() time.Duration { return 0 }
func (*textureEngine) Play()                   {}
func (*textureEngine) Pause()                  {}
func (*textureEngine) Seek(time.Duration)      {}
func (*textureEngine) SetLoop(bool)            {}
func (*textureEngine) SetRate(float64)         {}
func (*textureEngine) SetVolume(float64)       {}
func (*textureEngine) SetMuted(bool)           {}
func (e *textureEngine) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.closed {
		e.closed = true
		e.stop()
		e.pending.Release()
		e.shown.Release()
		e.native.close()
	}
	return nil
}
