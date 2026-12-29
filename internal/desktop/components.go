package desktop

import (
	_ "embed"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

//go:embed assets/logo.svg
var logoData []byte

//go:embed assets/lake.svg
var lakeData []byte

func symbol(paths string) *ui.SVG {
	return ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round">` + paths + `</svg>`))
}

var (
	logo       = ui.MustParseSVG(logoData)
	lake       = ui.MustParseSVG(lakeData)
	plus       = symbol(`<path d="M5 12h14M12 5v14"/>`)
	user       = symbol(`<circle cx="12" cy="8" r="4"/><path d="M4 21v-1a8 6 0 0 1 16 0v1"/>`)
	numberIcon = symbol(`<path d="M10 3 6 21 M18 3 14 21 M4 9h17 M3 15h17"/>`)
	mic        = symbol(`<rect x="9" y="2" width="6" height="12" rx="3"/><path d="M5 10v1a7 7 0 0 0 14 0v-1M12 18v4"/>`)
	micOff     = symbol(`<path d="M3 3l18 18M9 9v2a3 3 0 0 0 4.7 2.5M9.5 3.5A3 3 0 0 1 15 5v4M5 10v1a7 7 0 0 0 11.9 5M19 10v1q0 1-.4 2M12 18v4"/>`)
	gear       = symbol(`<path d="M9.5 4l.6-2h3.8l.6 2 2 1.2 2.2-.4 2 3.4-1.5 1.6v4.4l1.5 1.6-2 3.4-2.2-.4-2 1.2-.6 2h-3.8l-.6-2-2-1.2-2.2.4-2-3.4 1.5-1.6V9.8L3.3 8.2l2-3.4 2.2.4z"/><circle cx="12" cy="12" r="3.4"/>`)
	hangup     = symbol(`<path fill="currentColor" stroke="none" d="M1.1 12.8C6 6.4 18 6.4 22.9 12.8c.8 1.2-1.1 3.4-2 4.1-.7.6-1.4.5-2.1.1l-2.9-2.1-.2-2.5c-2.4-.9-5-.9-7.4 0l-.2 2.5L5.2 17c-.7.4-1.4.5-2.1-.1-.9-.7-2.8-2.9-2-4.1Z"/>`)
	users      = symbol(`<circle cx="9" cy="8" r="3.5"/><path d="M2 20v-1a7 5 0 0 1 14 0v1M16 5a3.5 3.5 0 0 1 0 6.5M18 14q4 1 4 6"/>`)
	copyIcon   = symbol(`<rect x="8" y="8" width="13" height="13" rx="3"/><path d="M16 5a2 2 0 0 0-2-2H6a3 3 0 0 0-3 3v8a2 2 0 0 0 2 2"/>`)

	volumeIcon  = symbol(`<path d="M3 9v6h4l5 4V5L7 9zM16 8a6 6 0 0 1 0 8m3-11a10 10 0 0 1 0 14"/>`)
	enterIcon   = symbol(`<path d="M4 12h14m-5-5 5 5-5 5M20 5v14"/>`)
	refreshIcon = symbol(`<path d="M20 4v6h-6M4 20v-6h6M5 9a8 8 0 0 1 14-2l1 3M4 14l1 3a8 8 0 0 0 14-2"/>`)

	// Material 3 dark color roles. Elevation changes the surface tone,
	// keeping the background, controls and modal layers distinct.
	dark                 = s.Hex("#101318")
	low                  = s.Hex("#191c22")
	tile                 = s.Hex("#1d2027")
	surface              = s.Hex("#272a31")
	raised               = s.Hex("#32353d")
	hover                = s.Hex("#3c404b")
	light                = s.Hex("#c2c6d1")
	foreground           = s.Hex("#e2e5ed")
	highlight            = s.Hex("#afc6ff")
	onPrimary            = s.Hex("#002e68")
	secondaryContainer   = s.Hex("#3e475d")
	onSecondaryContainer = s.Hex("#dae2ff")
	mint                 = s.Hex("#8bd6c1")
	mintContainer        = s.Hex("#164e43")
	line                 = s.Hex("#424752")
	outline              = s.Hex("#8e929e")
	white                = s.Hex("#fff")
	danger               = s.Hex("#ffb4ab")
	dangerContainer      = s.Hex("#713333")
	onDanger             = s.Hex("#5f1415")

	page       = s.Of(s.Width(s.Fill), s.Height(s.Fill))
	button     = s.Of(s.Height(48), s.Padding(0, 20), s.Gap(8), s.Radius(24), s.BorderWidth(0), s.FontSize(15), s.FontWeight(s.Medium), s.Justify(s.Center))
	primary    = s.Of(button, s.Background(highlight), s.TextColor(onPrimary), s.Hover(s.Background(s.Hex("#c1d4ff"))), s.Pressed(s.Background(s.Hex("#96b5fa"))))
	subtle     = s.Of(button, s.Background(secondaryContainer), s.TextColor(onSecondaryContainer), s.Hover(s.Background(s.Hex("#4d5870"))), s.Pressed(s.Background(s.Hex("#545f78"))))
	ghost      = s.Of(button, s.Background(s.Transparent), s.TextColor(light), s.Hover(s.Background(hover)), s.Pressed(s.Background(line)))
	textAction = s.Of(ghost, s.Height(40), s.Padding(0, 14), s.FontSize(14), s.TextColor(highlight))
	iconButton = s.Of(ghost, s.Width(48), s.Height(48), s.Padding(0))
	dialog     = s.Of(s.Background(surface), s.TextColor(foreground), s.BorderWidth(0), s.Radius(28), s.Padding(24), s.Gap(20))
)

func toggleSwitch(on *ui.Signal[bool], name string) ui.Element {
	// Keep native keyboard, switch role, checked state and focus handling.
	x := ui.AnimateTo(func() float32 {
		if on.Get() {
			return 20
		}
		return 0
	}, ui.Snappy)
	el := ui.SwitchBase(on).Label(name).Style(s.Width(52), s.Height(44), s.Radius(22), s.NoShrink(true), s.Justify(s.Center), s.Align(s.Center))
	el.Children(func() {
		ui.Box().Style(s.Width(52), s.Height(32), s.Radius(16), s.BorderWidth(2), s.BorderColor(outline), s.Background(raised),
			s.When(on, s.Background(highlight), s.BorderColor(highlight))).Children(func() {
			ui.Box().Style(s.Position(s.Absolute), s.Left(6), s.Top(6), s.Width(16), s.Height(16), s.Radius(12), s.Background(light),
				s.When(on, s.Left(2), s.Top(2), s.Width(24), s.Height(24), s.Background(onPrimary)), ui.LivePose(ui.AnimatedPose{X: x}))
		})
	})
	return el
}

func icon(image *ui.SVG, size int) {
	ui.Icon(image).Style(s.Width(size), s.Height(size))
}

func brand(color s.Color) {
	ui.Row().Style(s.Gap(10)).Children(func() {
		ui.Image(logo).Style(s.Width(34), s.Height(34))
		ui.Text("GoMeet").Style(s.FontWeight(s.Semibold), s.FontSize(22), s.LetterSpacing(-.65), s.TextColor(color))
	})
}

func action(name string, image *ui.SVG, style s.Attr, click func()) ui.Element {
	b := ui.Button("").Label(name).Style(style).OnClick(click)
	b.Children(func() {
		if image != nil {
			icon(image, 20)
		}
		ui.Text(name).Style(s.NoWrap(true))
	})
	return b
}

func field(value *ui.Signal[string], name, placeholder string, image *ui.SVG, enter func()) {
	// Permanent labels keep the purpose visible for filled and autofilled fields.
	ui.Column().Style(s.Gap(6)).Children(func() {
		ui.Text(name).Style(s.FontSize(14), s.TextColor(light), s.FontWeight(s.Medium), s.Margin(0, 0, 0, 2))
		ui.Row().Style(s.Gap(12), s.Height(52), s.Padding(0, 16), s.Radius(8), s.TextColor(light),
			s.Background(dark), s.BorderWidth(1), s.BorderColor(outline),
			s.Hover(s.BorderColor(foreground)), s.FocusWithin(s.TextColor(highlight), s.BorderColor(highlight), s.BorderWidth(2), s.Padding(0, 15))).Children(func() {
			icon(image, 20)
			ui.TextInput(value).OnSubmit(enter).Label(name).Placeholder(placeholder).
				Style(s.Grow(1), s.MinWidth(0), s.Height(44), s.FontSize(16), s.TextColor(foreground), s.Background(dark), s.BorderWidth(0), s.Padding(0), s.Focused(s.BorderWidth(0)))
		})
	})
}
