package desktop

import (
	"github.com/ddy314/gomeet/internal/vcodec"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/video"
	"golang.org/x/sys/windows"
)

func canPresent() bool { return true }

type textureState struct{ handles map[uint64]textureHandle }

func (s *textureState) close() {
	for _, tex := range s.handles {
		windows.CloseHandle(tex.handle)
	}
}

type textureHandle struct {
	handle windows.Handle
	shared *video.SharedTexture
}

func (e *textureEngine) makePicture(f *vcodec.Surface) (ui.VideoPicture, bool) {
	id := f.Handle
	if e.native.handles == nil {
		e.native.handles = make(map[uint64]textureHandle)
	}
	tex, ok := e.native.handles[id]
	if !ok {
		if len(e.native.handles) >= 6 {
			return ui.VideoPicture{}, false
		}
		proc := windows.CurrentProcess()
		if windows.DuplicateHandle(proc, windows.Handle(id), proc, &tex.handle, 0, false, windows.DUPLICATE_SAME_ACCESS) != nil {
			return ui.VideoPicture{}, false
		}
		if len(e.native.handles) == 0 {
			e.mu.Unlock()
			usable := canSampleTexture(tex.handle)
			e.mu.Lock()
			if !usable || e.closed {
				windows.CloseHandle(tex.handle)
				return ui.VideoPicture{}, false
			}
		}
		tex.shared = video.ShareTexture(uintptr(tex.handle))
		e.native.handles[id] = tex
	}
	return video.PictureD3D11(tex.shared, f.Width, f.Height, e.readback), true
}
