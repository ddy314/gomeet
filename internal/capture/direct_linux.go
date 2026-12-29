package capture

import (
	"context"
	"errors"
	"image"
	"os"
	"syscall"
	"time"

	"github.com/ddy314/gomeet/internal/vcodec"
	"github.com/godbus/dbus/v5"
)

const (
	desktopPortal    = "org.freedesktop.portal.Desktop"
	castInterface    = "org.freedesktop.portal.ScreenCast"
	requestInterface = "org.freedesktop.portal.Request"
	sessionInterface = "org.freedesktop.portal.Session"
)

type properties = map[string]dbus.Variant

// One private bus connection owns one permission grant. Closing it also
// releases an outstanding request if the user stops while choosing.
type portalStream struct {
	conn    *dbus.Conn
	portal  dbus.BusObject
	signals chan *dbus.Signal
	session dbus.ObjectPath
	node    uint32
	size    image.Point
	encoder *vcodec.PipeWireEncoder
	ctx     context.Context
	cancel  context.CancelFunc
}

func openDirect(ctx context.Context, src Source) (Direct, error) {
	enc := vcodec.ProbePipeWire(ctx)
	if enc == nil {
		return nil, nil
	}
	return connectPortal(ctx, src, enc)
}

func connectPortal(ctx context.Context, src Source, enc *vcodec.PipeWireEncoder) (Direct, error) {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return nil, nil
	}
	p := &portalStream{conn: conn, portal: conn.Object(desktopPortal, "/org/freedesktop/portal/desktop"),
		signals: make(chan *dbus.Signal, 16), encoder: enc}
	p.ctx, p.cancel = context.WithCancel(ctx)
	conn.Signal(p.signals)
	for _, iface := range []string{requestInterface, sessionInterface} {
		if err := conn.AddMatchSignalContext(ctx, dbus.WithMatchSender(desktopPortal), dbus.WithMatchInterface(iface)); err != nil {
			p.Close()
			return nil, nil
		}
	}
	if err := p.choose(src); err != nil {
		p.Close()
		return nil, err
	}
	go func() {
		defer p.cancel()
		for {
			select {
			case <-p.ctx.Done():
				return
			case sig, ok := <-p.signals:
				if !ok || (sig.Path == p.session && sig.Name == sessionInterface+".Closed") {
					return
				}
			}
		}
	}()
	return p, nil
}

func (p *portalStream) request(method string, args ...any) (properties, error) {
	var path dbus.ObjectPath
	if err := p.portal.CallWithContext(p.ctx, castInterface+"."+method, 0, args...).Store(&path); err != nil {
		return nil, errors.New("系统屏幕共享请求失败，请检查桌面门户")
	}
	for {
		select {
		case <-p.ctx.Done():
			p.conn.Object(desktopPortal, path).Call(requestInterface+".Close", dbus.FlagNoReplyExpected)
			return nil, p.ctx.Err()
		case sig, ok := <-p.signals:
			if !ok || (sig.Name == sessionInterface+".Closed" && sig.Path == p.session) {
				return nil, errors.New("系统已停止屏幕共享")
			}
			if sig.Path != path || sig.Name != requestInterface+".Response" {
				continue
			}
			var code uint32
			var results properties
			if dbus.Store(sig.Body, &code, &results) != nil || code != 0 {
				return nil, errors.New("已取消选择或系统拒绝了共享请求")
			}
			return results, nil
		}
	}
}

func (p *portalStream) choose(src Source) error {
	res, err := p.request("CreateSession", properties{"session_handle_token": dbus.MakeVariant("gomeet")})
	if err != nil {
		return err
	}
	handle, _ := res["session_handle"].Value().(string)
	p.session = dbus.ObjectPath(handle)
	if !p.session.IsValid() {
		return errors.New("桌面门户未返回有效的共享会话")
	}
	kind := uint32(1)
	if src.Window {
		kind = 2
	}
	opts := properties{"types": dbus.MakeVariant(kind), "multiple": dbus.MakeVariant(false)}
	var modes dbus.Variant
	if p.portal.CallWithContext(p.ctx, "org.freedesktop.DBus.Properties.Get", 0, castInterface, "AvailableCursorModes").Store(&modes) == nil {
		if bits, ok := modes.Value().(uint32); ok && bits&2 != 0 {
			opts["cursor_mode"] = dbus.MakeVariant(uint32(2))
		}
	}
	if _, err = p.request("SelectSources", p.session, opts); err != nil {
		return err
	}
	res, err = p.request("Start", p.session, "", properties{})
	if err != nil {
		return err
	}
	var streams []struct {
		Node  uint32
		Props properties
	}
	if res["streams"].Value() == nil || res["streams"].Store(&streams) != nil || len(streams) != 1 || streams[0].Node == 0 {
		return errors.New("桌面门户未提供唯一的共享画面")
	}
	p.node = streams[0].Node
	var size struct{ X, Y int32 }
	if dim := streams[0].Props["size"]; dim.Value() != nil && dim.Store(&size) == nil {
		p.size = image.Pt(int(size.X), int(size.Y))
	}
	return nil
}

func (p *portalStream) remote(ctx context.Context) (*os.File, error) {
	var fd dbus.UnixFD
	if err := p.portal.CallWithContext(ctx, castInterface+".OpenPipeWireRemote", 0, p.session, properties{}).Store(&fd); err != nil || fd < 0 {
		return nil, errors.New("无法连接共享画面")
	}
	syscall.CloseOnExec(int(fd))
	return os.NewFile(uintptr(fd), "portal-pipewire"), nil
}

func (p *portalStream) Encode(ctx context.Context, opts vcodec.Options, emit func([]byte)) error {
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(p.ctx, cancel)
	defer stop()
	err := p.encoder.Encode(child, opts.FitDesktop(p.size), p.node, p.remote, emit)
	if p.ctx.Err() != nil {
		return nil
	}
	return err
}

func (p *portalStream) Close() {
	p.cancel()
	if p.session.IsValid() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		p.conn.Object(desktopPortal, p.session).CallWithContext(ctx, sessionInterface+".Close", dbus.FlagNoReplyExpected)
	}
	p.conn.Close()
}
