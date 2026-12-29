package capture

import (
	"bufio"
	"context"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// A private bus and a fake chooser exercise the actual D-Bus wire types.
// Tests must never ask the desktop for real screen access.
type chooser struct {
	conn *dbus.Conn
	kind atomic.Uint32
	deny bool
}

const testSession dbus.ObjectPath = "/org/freedesktop/portal/desktop/session/gomeet"

func (c *chooser) reply(method string, code uint32, result properties) (dbus.ObjectPath, *dbus.Error) {
	path := dbus.ObjectPath("/org/freedesktop/portal/desktop/request/" + method)
	// Respond before the method returns, exercising early responses.
	if err := c.conn.Emit(path, requestInterface+".Response", code, result); err != nil {
		return "", dbus.MakeFailedError(err)
	}
	return path, nil
}
func (c *chooser) CreateSession(properties) (dbus.ObjectPath, *dbus.Error) {
	return c.reply("create", 0, properties{"session_handle": dbus.MakeVariant(string(testSession))})
}
func (c *chooser) SelectSources(_ dbus.ObjectPath, opts properties) (dbus.ObjectPath, *dbus.Error) {
	c.kind.Store(opts["types"].Value().(uint32))
	return c.reply("select", 0, properties{})
}
func (c *chooser) Start(_ dbus.ObjectPath, _ string, _ properties) (dbus.ObjectPath, *dbus.Error) {
	if c.deny {
		return c.reply("start", 1, properties{})
	}
	streams := []struct {
		ID   uint32
		Info properties
	}{{42, properties{"size": dbus.MakeVariant(struct{ X, Y int32 }{1920, 1200})}}}
	return c.reply("start", 0, properties{"streams": dbus.MakeVariant(streams)})
}

func isolatedBus(t *testing.T) *dbus.Conn {
	t.Helper()
	if _, err := exec.LookPath("dbus-daemon"); err != nil {
		t.Skip("dbus-daemon unavailable")
	}
	cmd := exec.CommandContext(t.Context(), "dbus-daemon", "--session", "--nofork", "--print-address=1")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	scan := bufio.NewScanner(out)
	if !scan.Scan() || scan.Text() == "" {
		t.Fatal("no private bus")
	}
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", scan.Text())
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if _, err = conn.RequestName(desktopPortal, dbus.NameFlagDoNotQueue); err != nil {
		t.Fatal(err)
	}
	return conn
}

func TestPortalChoice(t *testing.T) {
	for _, deny := range []bool{true, false} {
		t.Run(map[bool]string{true: "deny", false: "window"}[deny], func(t *testing.T) {
			c := &chooser{conn: isolatedBus(t), deny: deny}
			if err := c.conn.Export(c, "/org/freedesktop/portal/desktop", castInterface); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			d, err := connectPortal(ctx, Source{Window: !deny}, nil)
			if deny {
				if err == nil || d != nil || c.kind.Load() != 1 {
					t.Fatal("cancellation must stop capture", err)
				}
				return
			}
			if err != nil || d == nil {
				t.Fatal("window selection", err)
			}
			defer d.Close()
			p := d.(*portalStream)
			if p.node != 42 || p.size.X != 1920 || p.size.Y != 1200 || c.kind.Load() != 2 {
				t.Fatal("wrong node", p.node)
			}
			if err = c.conn.Emit(testSession, sessionInterface+".Closed", properties{}); err != nil {
				t.Fatal(err)
			}
			<-p.ctx.Done()
			if ctx.Err() != nil {
				t.Fatal("portal closure was ignored")
			}
		})
	}
}
