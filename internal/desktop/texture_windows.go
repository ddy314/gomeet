//go:build windows && (amd64 || arm64)

package desktop

import (
	"sync"
	"time"

	"github.com/ddy314/gomeet/internal/meeting"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/video"
	"golang.org/x/sys/windows"
)

// One NT handle per resolution. The decoder owns the original handles.
// MyGo opens each duplicate by ID and acquires key 0 while sampling.
type textureEngine struct {
	mu            sync.Mutex
	closed        bool
	handles       map[uint64]textureHandle
	picture       ui.VideoPicture
	width, height int
	fresh         bool
	wake          func()
	stop          func()
	readback      func([]byte) []byte
}
type textureHandle struct {
	handle windows.Handle
	shared *video.SharedTexture
}

func (p *player) attachTexture(pic *meeting.Picture) {
	view := ui.Current()
	e := &textureEngine{handles: make(map[uint64]textureHandle)}
	selected := ui.NewSignal[*ui.VideoPlayer](nil)
	var player *ui.VideoPlayer
	var disposed bool
	// A software window cannot draw a GPU-only picture. If MyGo requests
	// pixels, retire the helper and let the in-window decoder take over.
	fallback := sync.OnceFunc(func() {
		view.Post(func() {
			if !disposed {
				selected.Set(nil)
				player.Close()
			}
		})
	})
	e.readback = func([]byte) []byte { fallback(); return nil }
	publish := func(pid int, h uint64, w, height int) bool {
		first, ok := e.update(pid, h, w, height)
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

func (e *textureEngine) update(pid int, id uint64, w, h int) (bool, bool) {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return false, false
	}
	tex, ok := e.handles[id]
	if !ok {
		if len(e.handles) >= 6 {
			e.mu.Unlock()
			return false, false
		}
		child, err := windows.OpenProcess(windows.PROCESS_DUP_HANDLE, false, uint32(pid))
		if err != nil {
			e.mu.Unlock()
			return false, false
		}
		err = windows.DuplicateHandle(child, windows.Handle(id), windows.CurrentProcess(), &tex.handle, 0, false, windows.DUPLICATE_SAME_ACCESS)
		windows.CloseHandle(child)
		if err != nil {
			e.mu.Unlock()
			return false, false
		}
		if len(e.handles) == 0 {
			// The probe may initialize a driver. Never hold up UI cleanup.
			e.mu.Unlock()
			usable := canSampleTexture(tex.handle)
			e.mu.Lock()
			if !usable || e.closed {
				windows.CloseHandle(tex.handle)
				e.mu.Unlock()
				return false, false
			}
		}
		tex.shared = video.ShareTexture(uintptr(tex.handle))
		e.handles[id] = tex
	}
	first := e.width == 0
	e.picture = video.PictureD3D11(tex.shared, w, h, e.readback)
	e.width, e.height, e.fresh = w, h, true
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
		for _, tex := range e.handles {
			windows.CloseHandle(tex.handle)
		}
	}
	return nil
}
