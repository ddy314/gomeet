package vcodec

import (
	"context"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Surface holds one VA-API export on Linux, or a borrowed NT handle on
// Windows. A Linux renderer retains the mapping through its GPU fence.
type Surface struct {
	Width, Height int
	Handle        uint64
	DRM           [7]uint64
	mapping       uintptr
	release       func(uintptr)
	refs          atomic.Int32
}

func (s *Surface) Hold() { s.refs.Add(1) }
func (s *Surface) Release() {
	if s != nil && s.mapping != 0 && s.refs.Add(-1) == 0 {
		s.release(s.mapping)
	}
}

type textureAPI struct {
	open  func() uintptr
	push  func(uintptr, *byte, uint32, *textureRecord) int32
	close func(uintptr)
}
type textureRecord struct {
	Handle        uint64
	Width, Height uint32
}

var textures = sync.OnceValue(func() *textureAPI {
	a := new(textureAPI)
	if !loadBindings("gomeet-texture", map[string]any{"texture_open": &a.open, "texture_push": &a.push, "texture_close": &a.close}) {
		return nil
	}
	return a
})

// Presenter runs native calls on a dedicated thread, never on the network reader.
type Presenter struct {
	surface func(*Surface) bool
	ctx     context.Context
	cancel  context.CancelFunc
	units   chan []byte
	queued  atomic.Int64
	direct  atomic.Bool
	// Progress is reported by the decoder, independently of input.
	progress atomic.Uint64
	// Owned by the sole RTP reader.
	started      bool
	seen         uint64
	waitingSince time.Time
	lastInput    time.Time
}

func NewTexturePresenter(parent context.Context, surface func(*Surface) bool) *Presenter {
	if parent == nil || parent.Err() != nil || surface == nil || os.Getenv("MYGO_GPU") == "0" || os.Getenv("GOMEET_MEDIA") == "cli" {
		return nil
	}
	switch runtime.GOOS {
	case "windows":
		if !autoPresent("GOMEET_MYGO_D3D11") || textures() == nil {
			return nil
		}
	case "linux":
		if !autoPresent("GOMEET_GPU_FULLSCREEN") || nativeMedia() == nil {
			return nil
		}
	default:
		return nil
	}
	ctx, cancel := context.WithCancel(parent)
	return &Presenter{surface: surface, ctx: ctx, cancel: cancel, units: make(chan []byte, 12)}
}

func autoPresent(key string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("GOMEET_VIDEO_DECODER"))) {
	case "", "auto":
		switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
		case "", "auto", "1", "on", "true":
			return true
		}
	}
	return false
}

func (p *Presenter) Cancel()               { p.cancel() }
func (p *Presenter) Done() <-chan struct{} { return p.ctx.Done() }
func (p *Presenter) Direct() bool          { return p.direct.Load() }

// Submit never waits for a decoder. The regular player keeps displaying
// frames until the renderer confirms a hardware surface at playback start.
func (p *Presenter) Submit(unit []byte, key bool) bool {
	if p.ctx.Err() != nil || (!p.started && !key) {
		return false
	}
	// Watch for a stuck decoder during playback. A static
	// screen with no arriving frames must not time out the native viewer.
	if p.started || p.Direct() {
		progress := p.progress.Load()
		now := time.Now()
		if p.seen != progress || now.Sub(p.lastInput) > time.Second {
			p.seen, p.waitingSince = progress, now
		} else if now.Sub(p.waitingSince) > 5*time.Second {
			p.cancel()
			return false
		}
		p.lastInput = now
	}
	if key && len(p.units) > 2 {
		// A fresh IDR supersedes the entire compressed backlog, particularly
		// during a cold Vulkan startup. Never skip individual references.
	drain:
		for {
			select {
			case old := <-p.units:
				p.queued.Add(-int64(len(old)))
			default:
				break drain
			}
		}
	}
	// Bound queued access units by bytes too. A slow
	// GPU must not accumulate a full queue of multi-megabyte keyframes.
	if p.queued.Add(int64(len(unit))) > 8<<20 {
		p.queued.Add(-int64(len(unit)))
		p.cancel()
		return false
	}
	p.started = true
	select {
	case p.units <- unit:
		return p.direct.Load()
	default:
		p.queued.Add(-int64(len(unit)))
		p.cancel()
		return false
	}
}

func (p *Presenter) Run() {
	defer p.cancel()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var handle uintptr
	var mf *textureAPI
	var va *mediaAPI
	if runtime.GOOS == "windows" {
		mf = textures()
		handle = mf.open()
		if handle == 0 {
			return
		}
		defer mf.close(handle)
	} else {
		va = nativeMedia()
		handle = va.decoder(2)
		if handle == 0 {
			return
		}
		defer va.close(handle)
	}
	for {
		select {
		case <-p.ctx.Done():
			return
		case unit := <-p.units:
			p.queued.Add(-int64(len(unit)))
			if len(unit) == 0 || len(unit) > maxUnit {
				return
			}
			s := new(Surface)
			if mf != nil {
				var rec textureRecord
				n := mf.push(handle, &unit[0], uint32(len(unit)), &rec)
				if n < 0 {
					return
				}
				if n == 0 {
					continue
				}
				if rec.Handle == 0 {
					return
				}
				s.Handle, s.Width, s.Height = rec.Handle, int(rec.Width), int(rec.Height)
			} else {
				var size [2]int32
				n := va.decode(handle, &unit[0], int32(len(unit)), &size[0])
				if n < 0 {
					return
				}
				if n == 0 {
					continue
				}
				s.Width, s.Height = int(size[0]), int(size[1])
				s.mapping = va.export(handle, &s.DRM[0])
				if s.mapping == 0 {
					return
				}
				s.release = va.unmap
				s.refs.Store(1)
			}
			ok := p.publish(s)
			s.Release()
			if !ok {
				return
			}
		}
	}
}

func (p *Presenter) publish(s *Surface) bool {
	if s.Width < 2 || s.Height < 2 || s.Width > maxWidth || s.Height > maxHeight || p.ctx.Err() != nil || !p.surface(s) {
		return false
	}
	p.progress.Add(1)
	p.direct.Store(true)
	return true
}
