// Package capture streams a display or a window through the desktop's capture API.
package capture

import (
	"context"
	"errors"
	"fmt"
	"image"
	"runtime"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/screencapture"
)

// Source identifies a monitor or window on Windows. Linux defers the actual
// choice to the ScreenCast portal, so both kinds use ID zero.
type Source struct {
	Name   string
	ID     uint64
	Window bool
}

// Sources lists local choices without starting capture or opening any dialogs.
func Sources(ctx context.Context) ([]Source, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	switch runtime.GOOS {
	case "linux":
		return []Source{{Name: "整个屏幕"}, {Name: "单个窗口", Window: true}}, nil
	case "windows":
		if !mygo.App.IsReady() {
			return nil, errors.New("应用尚未就绪，暂时无法列出共享内容")
		}
		displays := mygo.Screen.Displays()
		windows, err := screencapture.Windows(ctx)
		if err != nil {
			return nil, fmt.Errorf("无法列出可共享的窗口：%w", err)
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return windowsSources(displays, windows), nil
	default:
		return nil, errors.New("当前系统不支持屏幕共享")
	}
}

func windowsSources(displays []mygo.Display, windows []screencapture.Window) []Source {
	sources := make([]Source, 0, len(displays)+len(windows))
	for i, d := range displays {
		name := fmt.Sprintf("屏幕 %d", i+1)
		if d.Primary {
			name += "（主屏幕）"
		}
		sources = append(sources, Source{Name: name, ID: uint64(d.ID)})
	}
	for _, w := range windows {
		name := strings.Join(strings.Fields(w.Title), " ")
		if w.App != "" && !strings.Contains(name, w.App) {
			name = w.App + " · " + name
		}
		sources = append(sources, Source{Name: name, ID: w.ID, Window: true})
	}
	return sources
}

func (s Source) native() screencapture.Source {
	if s.Window {
		return screencapture.WindowSource(s.ID)
	}
	return screencapture.DisplaySource(int64(s.ID))
}

// Stream calls emit synchronously with read-only images. The same image may
// recur when the screen is static. Emit at least every 200 ms to keep the
// encoder flushing. A system stop or closed window returns nil.
func Stream(ctx context.Context, src Source, fps int, emit func(*image.RGBA)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if fps < 1 || fps > 240 {
		return errors.New("共享帧率须在 1 到 240 之间")
	}
	if emit == nil {
		return errors.New("缺少共享画面接收器")
	}
	rec, err := screencapture.Record(ctx, src.native(), screencapture.Options{FrameRate: fps})
	if err != nil {
		return captureError(ctx, err)
	}
	defer rec.Stop()
	sample(ctx, rec.Frames(), rec.Done(), fps, emit)
	return captureError(ctx, rec.Err())
}

func captureError(ctx context.Context, err error) error {
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case err == nil:
		return nil
	case errors.Is(err, screencapture.ErrDenied):
		return errors.New("已取消选择或系统拒绝了共享请求")
	case errors.Is(err, screencapture.ErrNotFound):
		return errors.New("所选屏幕或窗口已关闭，请重新选择")
	case errors.Is(err, errors.ErrUnsupported):
		if runtime.GOOS == "linux" {
			return errors.New("无法使用系统屏幕共享，请检查桌面门户和 PipeWire 是否可用")
		}
		return errors.New("系统不支持所选的共享方式")
	default:
		return fmt.Errorf("采集共享画面失败：%w", err)
	}
}

// MyGo supplies changed frames and drops old ones when its two slots fill.
// Wake on changes or the next idle refresh, without polling a static desktop.
func sample(ctx context.Context, frames <-chan screencapture.Frame, done <-chan struct{}, fps int, emit func(*image.RGBA)) {
	const idle = 200 * time.Millisecond
	period := min(time.Second/time.Duration(fps), idle)
	timer := time.NewTimer(idle)
	timer.Stop() // Wait for the first image before scheduling repeats.
	defer timer.Stop()
	var next time.Time
	var latest *image.RGBA
	for {
		select {
		case <-ctx.Done():
			return
		case <-done:
			return
		case f, ok := <-frames:
			if !ok {
				return
			}
			latest = f.Image
			if wait := time.Until(next); wait > 0 {
				timer.Reset(wait)
				continue
			}
		case <-timer.C:
		}
		// A slow encoder may have left more than one image in MyGo's queue.
		for len(frames) > 0 {
			latest = (<-frames).Image
		}
		select {
		case <-ctx.Done():
			return
		case <-done:
			return
		default:
		}
		// Keep a steady cadence through timer jitter, but skip missed periods.
		if now := time.Now(); now.Sub(next) >= period {
			next = now
		}
		next = next.Add(period)
		timer.Reset(idle)
		emit(latest)
	}
}
