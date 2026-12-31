package loopback

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"time"

	"github.com/ebitengine/purego"
)

type pipewire struct {
	init   func()
	open   func(string) uintptr
	close  func(uintptr)
	step   func(uintptr, *float32, *uint32) int32
	next   func(uintptr, uintptr, *uint32, *int32) uintptr
	get    func(uintptr, string) string
	link   func(uintptr, uint32, uint32) uintptr
	unlink func(uintptr)
}

var loadPipeWire = sync.OnceValue(func() *pipewire {
	exe, err := os.Executable()
	if err != nil {
		return nil
	}
	h, err := purego.Dlopen(filepath.Join(filepath.Dir(exe), "libgomeet-pw.so"), purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return nil
	}
	p := &pipewire{}
	for name, f := range map[string]any{
		"init": &p.init, "open": &p.open, "close": &p.close, "step": &p.step,
		"next": &p.next, "get": &p.get, "link": &p.link, "unlink": &p.unlink,
	} {
		addr, err := purego.Dlsym(h, "gm_pw_"+name)
		if err != nil {
			_ = purego.Dlclose(h)
			return nil
		}
		purego.RegisterFunc(f, addr)
	}
	p.init()
	return p
})

// Read only routing metadata and only after PipeWire reports a graph change.
// Keep the same Go playback allowlist as the compatibility backend.
func (p *pipewire) snapshot(h uintptr) pwGraph {
	kinds := [...]string{"PipeWire:Interface:Client", "PipeWire:Interface:Node", "PipeWire:Interface:Port", "PipeWire:Interface:Link"}
	keys := [...][]string{
		{"application.process.id", "pipewire.sec.pid"},
		{"application.process.id", "media.class", "node.name", "node.virtual", "client.id"},
		{"node.id", "audio.channel", "port.direction", "port.name", "port.monitor", "port.physical"},
		{"link.output.port", "link.input.port", "link.output.node", "link.input.node"},
	}
	g := pwGraph{}
	var id uint32
	var kind int32
	var obj uintptr
	for {
		obj = p.next(h, obj, &id, &kind)
		if obj == 0 {
			break
		}
		props := pwProps{}
		for _, k := range keys[kind] {
			if v := p.get(obj, k); v != "" {
				props[k] = v
			}
		}
		g[int(id)] = pwObject{ID: int(id), Type: kinds[kind], Info: &struct{ Props pwProps }{props}}
	}
	// A global can be announced before its full metadata. In particular
	// do not treat a PulseAudio daemon PID as the real stream's owner.
	for id, o := range g {
		if o.Type != "PipeWire:Interface:Node" {
			continue
		}
		props := g.props(id)
		if client := props.id("client.id"); client != 0 && len(g.props(client)) == 0 {
			delete(g, id)
		}
	}
	return g
}

func (p *pipewire) stream(ctx context.Context, name string, emit func([]float32)) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	h := p.open(name)
	if h == 0 {
		return hint("无法连接 PipeWire，请检查音频服务")
	}
	defer p.close(h)
	links := make(map[route]uintptr)
	defer func() {
		for _, proxy := range links {
			p.unlink(proxy)
		}
	}()
	self := strconv.Itoa(os.Getpid())
	deadline := time.Now().Add(5 * time.Second)
	var pcm [8192]float32
	var mono [480]float32
	var node uint32
	var active, ready bool
	var linkDeadline time.Time
	// WirePlumber configures and sometimes replaces the recorder ports
	// immediately after registration. Linking before that negotiation ends
	// can leave an apparently connected recorder that never emits samples.
	var settle time.Time
	used := 0
	for ctx.Err() == nil {
		n := p.step(h, &pcm[0], &node)
		if !ready && time.Now().After(deadline) {
			return hint("PipeWire 共享端口初始化超时，请重新开启共享声音")
		}
		if !linkDeadline.IsZero() && time.Now().After(linkDeadline) {
			return hint("PipeWire 未确认应用播放连接，请检查音频权限")
		}
		if n == -2 || !settle.IsZero() && !time.Now().Before(settle) {
			graph := p.snapshot(h)
			for id := range graph {
				props := graph.props(id)
				// The private input must match both the stream's bound id and name.
				if id != int(node) && props["node.name"] == name {
					delete(graph, id)
				}
			}
			want, configured := graph.routes(name, self)
			if !ready && configured {
				settle = time.Now().Add(120 * time.Millisecond)
			}
			if ready && !configured {
				settle = time.Time{}
				deadline = time.Now().Add(5 * time.Second)
			}
			ready = configured
			active = false
			for id, obj := range graph {
				if obj.Type != "PipeWire:Interface:Link" {
					continue
				}
				props := graph.props(id)
				if props.id("link.input.node") != int(node) {
					continue
				}
				r := route{props.id("link.output.port"), props.id("link.input.port")}
				if graph.props(r.from) == nil || graph.props(r.to) == nil {
					continue
				}
				if want[r] == "" || links[r] == 0 {
					return hint("检测到非应用播放源，已停止声音共享")
				}
				active = true
			}
			for r, proxy := range links {
				if want[r] == "" {
					p.unlink(proxy)
					delete(links, r)
				}
			}
			if ready && !time.Now().Before(settle) {
				settle = time.Time{}
				for r := range want {
					if links[r] != 0 {
						continue
					}
					v := p.link(h, uint32(r.from), uint32(r.to))
					if v == 0 {
						return hint("无法连接应用播放流，请重新开启共享声音")
					}
					links[r] = v
				}
			}
			if active || len(links) == 0 {
				linkDeadline = time.Time{}
			} else if linkDeadline.IsZero() {
				linkDeadline = time.Now().Add(4 * time.Second)
			}
			if !active {
				used = 0
			}
			continue
		}
		if n < 0 {
			return hint("PipeWire 音频采集已中断，请重新开启共享声音")
		}
		if !active || ctx.Err() != nil {
			continue
		}
		for i := int32(0); i < n; i += 2 {
			v := (pcm[i] + pcm[i+1]) * 0.5
			if v != v {
				v = 0
			}
			mono[used] = max(-1, min(1, v))
			used++
			if used == len(mono) {
				emit(mono[:])
				used = 0
			}
		}
	}
	return ctx.Err()
}
