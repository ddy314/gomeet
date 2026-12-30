package desktop

import (
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// Material 3 standard and emphasized deceleration. MyGo resolves the
// user's reduced-motion preference before moving any element.
var (
	stateMotion = ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: 150 * time.Millisecond, Ease: ui.CubicBezier(.2, 0, 0, 1), Oklab: true}})
	reveal      = s.Of(s.Enter(s.Opacity(0), s.Y(8), s.Scale(.96)), s.Exit(s.Opacity(0), s.Y(4)),
		ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: 250 * time.Millisecond, Ease: ui.CubicBezier(.05, .7, .1, 1)}, ExitDuration: 100 * time.Millisecond, Flip: true}))
	feedback   = s.Of(stateMotion, s.Hover(s.Y(-2)), s.Pressed(s.Y(0), s.Scale(.94)), s.Focused(s.BorderColor(highlight)))
	callButton = s.Of(control, s.Width(52), s.Height(52), s.Padding(0), s.Radius(26), feedback,
		s.Hover(s.Background(s.Hex("#484c56"))), s.Pressed(s.Radius(16), s.Background(s.Hex("#515560"))))
	activeButton = s.Of(s.Background(mintContainer), s.TextColor(mint), s.Radius(17), s.Hover(s.Background(s.Hex("#256255"))), s.Pressed(s.Background(s.Hex("#306e60"))))
	wave         = symbol(`<path d="M3 10v4M7.5 6v12M12 3v18M16.5 7v10M21 10v4"/>`)
)
