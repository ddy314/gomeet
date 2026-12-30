package vcodec

import (
	"bufio"
	"context"
	"encoding/binary"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"time"
)

// Presenter is an optional native decoder. It sees compressed video
// only, never room credentials or audio. A missing or incompatible helper
// leaves the in-window decoder in charge.
type Presenter struct {
	path string
	// A shared-texture decoder writes a fixed-size record per frame.
	surface func(pid int, handle uint64, width, height int) bool
	ctx     context.Context
	cancel  context.CancelFunc
	units   chan []byte
	queued  atomic.Int64
	direct  atomic.Bool
	// Progress is reported by the decoder, independently of pipe writes.
	progress atomic.Uint64
	// Owned by the sole RTP reader.
	started      bool
	seen         uint64
	waitingSince time.Time
	lastInput    time.Time
}

func NewPresenter(parent context.Context) *Presenter {
	if runtime.GOOS != "linux" || !autoPresent("GOMEET_GPU_FULLSCREEN") {
		return nil
	}
	return newPresenter(parent, "gomeet-present")
}

func NewTexturePresenter(parent context.Context, surface func(int, uint64, int, int) bool) *Presenter {
	if runtime.GOOS != "windows" || !autoPresent("GOMEET_MYGO_D3D11") || os.Getenv("MYGO_GPU") == "0" || surface == nil {
		return nil
	}
	p := newPresenter(parent, "gomeet-texture.exe")
	if p != nil {
		p.surface = surface
	}
	return p
}

// The helper itself probes the current stream and driver. An explicit
// FFmpeg decoder selection takes precedence over automatic presentation.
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

func newPresenter(parent context.Context, name string) *Presenter {
	if parent == nil || parent.Err() != nil {
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return nil
	}
	path, err := exec.LookPath(filepath.Join(filepath.Dir(exe), name))
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithCancel(parent)
	return &Presenter{path: path, ctx: ctx, cancel: cancel, units: make(chan []byte, 64)}
}

func (p *Presenter) Cancel() { p.cancel() }

// Submit never waits for a decoder. The regular player keeps displaying
// frames until the child confirms a hardware surface at playback start.
func (p *Presenter) Submit(unit []byte, key bool) bool {
	if p.ctx.Err() != nil || (!p.started && !key) {
		return false
	}
	// Watch for a stuck decoder even when it still drains stdin. A static
	// screen with no arriving frames must not time out the native viewer.
	if p.direct.Load() {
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

// Run reports true only on a user exit. Hardware failures and timeouts
// fall back to the standard fullscreen view.
func (p *Presenter) Run() bool {
	defer p.cancel()
	cmd := exec.CommandContext(p.ctx, p.path)
	hideWindow(cmd)
	if os.Getenv("GOMEET_PROBE_PRESENT") == "1" {
		cmd.Stderr = os.Stderr
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return false
	}
	defer in.Close()
	out, err := cmd.StdoutPipe()
	if err != nil {
		return false
	}
	defer out.Close()
	if cmd.Start() != nil {
		return false
	}
	deadline := time.AfterFunc(5*time.Second, p.cancel)
	defer deadline.Stop()
	go p.feed(in)
	var userExit bool
	if p.surface != nil {
		p.readSurfaces(out, deadline, cmd.Process.Pid)
	} else {
		userExit = p.readStatus(out, deadline)
	}
	userExit = userExit && p.ctx.Err() == nil
	p.cancel()
	_ = cmd.Wait()
	return userExit
}

// Reject invalid, truncated or unimportable textures before switching.
func (p *Presenter) readSurfaces(out io.Reader, deadline *time.Timer, pid int) {
	var record [16]byte
	for {
		if _, err := io.ReadFull(out, record[:]); err != nil {
			return
		}
		handle := binary.LittleEndian.Uint64(record[:])
		w, h := int(binary.LittleEndian.Uint32(record[8:])), int(binary.LittleEndian.Uint32(record[12:]))
		if w < 2 || h < 2 || w > maxWidth || h > maxHeight || handle == 0 || !p.surface(pid, handle, w, h) {
			return
		}
		if !p.direct.Load() {
			if !deadline.Stop() {
				return
			}
			p.direct.Store(true)
		}
		p.progress.Add(1)
	}
}

// A clean process exit can also mean an unavailable video output. Only
// an explicit action in the native window dismisses GoMeet fullscreen.
func (p *Presenter) readStatus(out io.Reader, deadline *time.Timer) bool {
	scan := bufio.NewScanner(out)
	scan.Buffer(make([]byte, 64), 64)
	for scan.Scan() {
		switch scan.Text() {
		case "ready vulkan", "ready vaapi", "ready nvdec":
			if p.direct.Load() || !deadline.Stop() {
				return false
			}
			p.direct.Store(true)
		case "frame":
			if !p.direct.Load() {
				return false
			}
			p.progress.Add(1)
		case "leave":
			return true
		default:
			return false
		}
	}
	return false
}

func (p *Presenter) feed(w io.WriteCloser) {
	defer w.Close()
	aud := []byte{0, 0, 0, 1, 9, 0xf0}
	for {
		select {
		case <-p.ctx.Done():
			return
		case b := <-p.units:
			p.queued.Add(-int64(len(b)))
			prefix := aud
			if p.surface != nil {
				prefix = binary.LittleEndian.AppendUint32(aud[:0], uint32(len(b)))
			}
			if _, err := w.Write(prefix); err != nil {
				return
			}
			if _, err := w.Write(b); err != nil {
				return
			}
		}
	}
}
