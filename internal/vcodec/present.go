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
	started bool // sole RTP reader
}

func NewPresenter(parent context.Context) *Presenter {
	if runtime.GOOS != "linux" || os.Getenv("GOMEET_GPU_FULLSCREEN") != "1" {
		return nil
	}
	return newPresenter(parent, "gomeet-present")
}

func NewTexturePresenter(parent context.Context, surface func(int, uint64, int, int) bool) *Presenter {
	if runtime.GOOS != "windows" || os.Getenv("GOMEET_MYGO_D3D11") != "1" || surface == nil {
		return nil
	}
	p := newPresenter(parent, "gomeet-texture.exe")
	if p != nil {
		p.surface = surface
	}
	return p
}

func newPresenter(parent context.Context, name string) *Presenter {
	if parent == nil || os.Getenv("GOMEET_VIDEO_DECODER") == "software" {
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
	if p.surface != nil {
		var record [16]byte
		for {
			if _, err := io.ReadFull(out, record[:]); err != nil {
				break
			}
			handle := binary.LittleEndian.Uint64(record[:])
			w, h := int(binary.LittleEndian.Uint32(record[8:])), int(binary.LittleEndian.Uint32(record[12:]))
			if w < 2 || h < 2 || w > maxWidth || h > maxHeight || handle == 0 || !p.surface(cmd.Process.Pid, handle, w, h) {
				break
			}
			deadline.Reset(5 * time.Second)
			p.direct.Store(true)
		}
		p.cancel()
		_ = cmd.Wait()
		return false
	}
	line, _ := bufio.NewReader(io.LimitReader(out, 64)).ReadString('\n')
	switch strings.TrimSpace(line) {
	case "ready vulkan", "ready vaapi", "ready nvdec":
		deadline.Stop()
		p.direct.Store(true)
	}
	return cmd.Wait() == nil && p.ctx.Err() == nil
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
