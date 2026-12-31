//go:build linux

package loopback

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"strconv"
	"sync/atomic"
	"time"
)

// Stream adds passive links from application outputs to a private, initially
// disconnected PipeWire stream. No sink monitor, default device or microphone
// is opened. Destroying the private stream removes all its links.
func Stream(parent context.Context, emit func([]float32)) error {
	if err := parent.Err(); err != nil {
		return err
	}
	name := fmt.Sprintf("gomeet-share-%d-%d", os.Getpid(), time.Now().UnixNano())
	if os.Getenv("GOMEET_MEDIA") != "cli" {
		if p := loadPipeWire(); p != nil {
			return p.stream(parent, name, emit)
		}
	}
	for _, tool := range []string{"pw-record", "pw-dump", "pw-link"} {
		if _, err := exec.LookPath(tool); err != nil {
			return hint("共享电脑音频需要安装 " + tool)
		}
	}
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)

	props := fmt.Sprintf(`{"node.name":"%s","node.autoconnect":false,"stream.dont-remix":true,"adapter.auto-port-config":{"mode":"dsp","position":"preserve"}}`, name)
	record := exec.CommandContext(ctx, "pw-record", "--target", "0", "--properties", props,
		"--latency", "10ms", "--raw", "--format", "f32", "--rate", "48000", "--channels", "2", "--channel-map", "FL,FR", "-")
	dump := exec.CommandContext(ctx, "pw-dump", "-N", "-m")
	pcm, err := record.StdoutPipe()
	if err != nil {
		return err
	}
	events, err := dump.StdoutPipe()
	if err != nil {
		pcm.Close()
		return err
	}
	if err := dump.Start(); err != nil {
		pcm.Close()
		return hint("无法监听 PipeWire 播放流，请检查音频服务")
	}
	if err := record.Start(); err != nil {
		cancel(err)
		dump.Wait()
		return hint("无法启动 pw-record，请检查 PipeWire 服务")
	}

	var enabled atomic.Bool
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		_ = readPCM(pcm, func(buf []float32) {
			if enabled.Load() && ctx.Err() == nil {
				emit(buf)
			}
		})
		cancel(hint("PipeWire 音频采集已中断，请重新开启共享声音"))
	}()
	timeout := time.AfterFunc(5*time.Second, func() {
		cancel(hint("PipeWire 共享端口初始化超时，请重新开启共享声音"))
	})
	self := strconv.Itoa(os.Getpid())
	err = watchGraph(events, name, self, func(ready, active bool) {
		if ready {
			timeout.Stop()
		}
		enabled.Store(active)
	}, func(out int, target string) error {
		err := exec.CommandContext(ctx, "pw-link", "--passive", strconv.Itoa(out), target).Run()
		if err != nil && ctx.Err() == nil {
			// WirePlumber can rebuild the recorder ports while pw-link resolves
			// their names, before pw-dump -m reports the new IDs. Verify the
			// current graph instead of relying on localized "File exists" text.
			data, queryErr := exec.CommandContext(ctx, "pw-dump", "-N").Output()
			var snapshot []pwObject
			if queryErr == nil && json.Unmarshal(data, &snapshot) == nil &&
				linkResolved(snapshot, name, self, out, target) {
				return nil
			}
		}
		return err
	})
	timeout.Stop()
	if _, ok := err.(hint); ok {
		cancel(err)
	} else {
		cancel(hint("PipeWire 播放流监听已中断，请检查音频服务"))
	}
	<-exited
	record.Wait()
	dump.Wait()
	if parent.Err() != nil {
		return parent.Err()
	}
	return context.Cause(ctx)
}

// PipeWire mixes the applications on each channel. Average left and right
// before limiting peaks. The callback borrows one 10 ms block at a time.
func readPCM(src io.Reader, emit func([]float32)) error {
	var raw [480 * 8]byte
	var mono [480]float32
	for {
		if _, err := io.ReadFull(src, raw[:]); err != nil {
			return err
		}
		for i := range mono {
			l := math.Float32frombits(binary.NativeEndian.Uint32(raw[i*8:]))
			r := math.Float32frombits(binary.NativeEndian.Uint32(raw[i*8+4:]))
			v := (l + r) * 0.5
			if v != v {
				v = 0
			}
			mono[i] = max(-1, min(1, v))
		}
		emit(mono[:])
	}
}
