package desktop

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// The window owns the state machine. Only the blocking check or install runs
// in the background, with exactly one result even if the window has closed.
type updates struct {
	version             string
	status              *ui.Signal[string]
	banner              *ui.Signal[string]
	next                time.Time
	pending             *mygo.Update
	done                chan updateResult
	cancel              context.CancelFunc
	ready               bool
	restart             time.Time
	lastName, lastInput string
	relaunch            func(...string)
}

type updateResult struct {
	update *mygo.Update
	err    error
}

func newUpdates() *updates {
	version := mygo.App.Version()
	if version == "" {
		return nil // plain go build / go run
	}
	u := &updates{
		version: version, status: ui.NewSignal("将在后台自动检查更新"),
		banner: ui.NewSignal(""), relaunch: mygo.App.Relaunch,
	}
	// The archive and relaunch path must agree. Otherwise a renamed old
	// executable would keep downloading the same update on every launch.
	exe, err := os.Executable()
	name := "gomeet"
	if runtime.GOOS == "windows" {
		name = "GoMeet.exe"
	}
	if err != nil || filepath.Base(exe) != name {
		u.status.Set("恢复程序原名 " + name + " 后可自动更新")
		u.relaunch = nil
	}
	return u
}

func (u *updates) close() {
	if u != nil && u.done != nil {
		u.cancel()
		<-u.done
	}
}

func (u *updates) check() {
	if u.relaunch == nil || u.done != nil || u.pending != nil || u.ready {
		return
	}
	u.status.Set("正在检查更新…")
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	u.cancel = cancel
	done := make(chan updateResult, 1)
	u.done = done
	go func() {
		up, err := mygo.Updater.Check(ctx)
		done <- updateResult{up, err}
	}()
}

func (u *updates) install() {
	u.status.Set("正在下载并验证更新…")
	u.banner.Set("正在更新 GoMeet…")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	u.cancel = cancel
	done := make(chan updateResult, 1)
	u.done = done
	go func(up *mygo.Update) {
		done <- updateResult{err: up.Install(ctx, nil)}
	}(u.pending)
}

func (u *updates) complete(now time.Time, result updateResult) {
	u.cancel()
	u.done = nil
	u.banner.Set("")
	u.next = now.Add(4 * time.Hour)
	switch {
	case result.err != nil:
		u.pending = nil
		u.next = now.Add(15 * time.Minute)
		if errors.Is(result.err, mygo.ErrUpdatesDisabled) {
			u.status.Set("无法自动更新，请检查安装目录及上级目录的写入权限")
		} else {
			u.status.Set("更新失败，15 分钟后自动重试")
		}
		log.Printf("GoMeet 更新失败: %v", result.err)
	case u.pending != nil:
		u.ready = true
		u.status.Set("已安装更新，回到首页后自动重启")
	case result.update != nil:
		u.pending = result.update
		u.status.Set("有可用更新，回到首页后自动安装")
	default:
		u.status.Set("已是最新版本")
	}
}

func (a *app) updateTick() {
	u, now := a.updates, a.now.Peek()
	if u.relaunch == nil {
		return
	}
	if u.done != nil {
		select {
		case result := <-u.done:
			u.complete(now, result)
		default:
			return
		}
	}
	if u.pending == nil {
		if !now.Before(u.next) {
			u.check()
		}
		return
	}
	// A meeting may have started during a download. Recheck all of the
	// guards before each restart, including the end of the countdown.
	if a.session != nil || a.busy.Peek() || a.inCall.Peek() || a.settings.Peek() != "" || a.invitation.Peek() != "" {
		u.restart = time.Time{}
		u.banner.Set("")
		return
	}
	if !u.ready {
		u.install()
		return
	}
	// Give someone still typing a name or meeting number the full countdown
	// after their last edit. Joining takes precedence over restarting.
	name, input := a.name.Peek(), a.input.Peek()
	if u.restart.IsZero() || name != u.lastName || input != u.lastInput {
		u.lastName, u.lastInput = name, input
		u.restart = now.Add(5 * time.Second)
	}
	if left := u.restart.Sub(now); left > 0 {
		u.banner.Set(fmt.Sprintf("更新已安装，%d 秒后重启", (left+time.Second-1)/time.Second))
		return
	}
	// Replace the original launch arguments. Replaying a previous invitation
	// would silently join the meeting again after the user left it.
	u.relaunch("--updated")
}

func (a *app) updateSummary() string {
	u := a.updates
	return "GoMeet " + strings.TrimPrefix(u.version, "v") + " · " + u.status.Get()
}
