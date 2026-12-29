//go:build linux

package loopback

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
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
	for _, tool := range []string{"pw-record", "pw-dump", "pw-link"} {
		if _, err := exec.LookPath(tool); err != nil {
			return fmt.Errorf("共享电脑声音需要 PipeWire 工具 %s", tool)
		}
	}
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	name := fmt.Sprintf("gomeet-share-%d-%d", os.Getpid(), time.Now().UnixNano())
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
		return fmt.Errorf("无法监听 PipeWire 播放流：%w", err)
	}
	if err := record.Start(); err != nil {
		cancel(err)
		dump.Wait()
		return fmt.Errorf("无法启动电脑声音共享：%w", err)
	}

	var enabled atomic.Bool
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		err := readPCM(pcm, func(buf []float32) {
			if enabled.Load() && ctx.Err() == nil {
				emit(buf)
			}
		})
		cancel(fmt.Errorf("电脑声音采集已停止：%w", err))
	}()
	timeout := time.AfterFunc(5*time.Second, func() {
		cancel(errors.New("无法建立 PipeWire 共享输入端口"))
	})
	err = watchGraph(events, name, strconv.Itoa(os.Getpid()), func(ready, active bool) {
		if ready {
			timeout.Stop()
		}
		enabled.Store(active)
	}, func(out int, target string) error {
		port := strconv.Itoa(out)
		err := exec.CommandContext(ctx, "pw-link", "--passive", port, target).Run()
		if err != nil && ctx.Err() == nil {
			// A short-lived application may already have closed its port.
			// Only ignore the failure if PipeWire confirms it disappeared.
			data, queryErr := exec.CommandContext(ctx, "pw-dump", "-N", port).Output()
			var objects []pwObject
			if queryErr == nil && (len(data) == 0 || json.Unmarshal(data, &objects) == nil) {
				for _, o := range objects {
					if o.ID == out && o.Type == "PipeWire:Interface:Port" {
						return err
					}
				}
				return nil
			}
		}
		return err
	})
	timeout.Stop()
	cancel(fmt.Errorf("PipeWire 播放流监听已停止：%w", err))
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
