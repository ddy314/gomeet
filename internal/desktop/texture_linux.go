package desktop

import (
	"github.com/ddy314/gomeet/internal/vcodec"
	"github.com/egoist/mygo/gomeetbridge"
	"github.com/egoist/mygo/ui"
	"golang.org/x/sys/unix"
	"slices"
	"sync"
)

var modifiers = sync.OnceValue(gomeetbridge.Modifiers)

func canPresent() bool { return len(modifiers()) != 0 }

type textureState struct{}

func (*textureState) close() {}
func (e *textureEngine) makePicture(f *vcodec.Surface) (ui.VideoPicture, bool) {
	d := f.DRM
	if !slices.Contains(modifiers(), d[0]) {
		return ui.VideoPicture{}, false
	}
	var id uint64
	for i := range 2 {
		var st unix.Stat_t
		if d[3+i*3] < uint64(f.Width) || d[3+i*3] > 1<<20 || d[2+i*3] > 1<<30 || unix.Fstat(int(d[1+3*i]), &st) != nil {
			return ui.VideoPicture{}, false
		}
		id = id<<32 | uint64(uint32(st.Ino))
	}
	return gomeetbridge.Picture(d, id, f.Width, f.Height, f, e.readback), true
}
