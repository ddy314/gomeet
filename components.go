package main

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
	logo     = ui.MustParseSVG(logoData)
	lake     = ui.MustParseSVG(lakeData)
	plus     = symbol(`<path d="M5 12h14M12 5v14"/>`)
	user     = symbol(`<circle cx="12" cy="8" r="4"/><path d="M4 21v-1a8 6 0 0 1 16 0v1"/>`)
	link     = symbol(`<path d="M9.5 14.5l5-5M8.3 10l-3.8 3.8a4.2 4.2 0 1 0 6 6l3.7-3.7M10 8l3.8-3.8a4.2 4.2 0 1 1 6 6L16 14"/>`)
	mic      = symbol(`<rect x="9" y="2" width="6" height="12" rx="3"/><path d="M5 10v1a7 7 0 0 0 14 0v-1M12 18v4"/>`)
	micOff   = symbol(`<path d="M3 3l18 18M9 9v2a3 3 0 0 0 4.7 2.5M9.5 3.5A3 3 0 0 1 15 5v4M5 10v1a7 7 0 0 0 11.9 5M19 10v1q0 1-.4 2M12 18v4"/>`)
	gear     = symbol(`<path d="M9.5 4l.6-2h3.8l.6 2 2 1.2 2.2-.4 2 3.4-1.5 1.6v4.4l1.5 1.6-2 3.4-2.2-.4-2 1.2-.6 2h-3.8l-.6-2-2-1.2-2.2.4-2-3.4 1.5-1.6V9.8L3.3 8.2l2-3.4 2.2.4z"/><circle cx="12" cy="12" r="3.4"/>`)
	world    = symbol(`<circle cx="12" cy="12" r="9.5"/><ellipse cx="12" cy="12" rx="4" ry="9.5"/><path d="M3 12h18"/>`)
	wifi     = symbol(`<path d="M2 8a16 16 0 0 1 20 0M5 12a11 11 0 0 1 14 0M8.5 16a6 6 0 0 1 7 0M12 20v-.2"/>`)
	hangup   = symbol(`<path fill="currentColor" stroke="none" d="M1.1 12.8C6 6.4 18 6.4 22.9 12.8c.8 1.2-1.1 3.4-2 4.1-.7.6-1.4.5-2.1.1l-2.9-2.1-.2-2.5c-2.4-.9-5-.9-7.4 0l-.2 2.5L5.2 17c-.7.4-1.4.5-2.1-.1-.9-.7-2.8-2.9-2-4.1Z"/>`)
	users    = symbol(`<circle cx="9" cy="8" r="3.5"/><path d="M2 20v-1a7 5 0 0 1 14 0v1M16 5a3.5 3.5 0 0 1 0 6.5M18 14q4 1 4 6"/>`)
	arrow    = symbol(`<path d="M9 6l6 6-6 6"/>`)
	copyIcon = symbol(`<rect x="8" y="8" width="13" height="13" rx="3"/><path d="M16 5a2 2 0 0 0-2-2H6a3 3 0 0 0-3 3v8a2 2 0 0 0 2 2"/>`)

	dark       = s.Hex("#131821")
	tile       = s.Hex("#242c3c")
	surface    = s.Hex("#202736")
	raised     = s.Hex("#30394b")
	hover      = s.Hex("#39455b")
	light      = s.Hex("#c1cada")
	foreground = s.Hex("#edf1f8")
	highlight  = s.Hex("#91bbff")
	mint       = s.Hex("#56dbac")
	blue       = s.Hex("#2266ed")
	blueHover  = s.Hex("#1658d9")
	blueDown   = s.Hex("#104bc3")
	line       = s.Hex("#404c60")
	white      = s.Hex("#fff")
	danger     = s.Hex("#ffaeb0")
	page       = s.Of(s.Width(s.Fill), s.Height(s.Fill))
	button     = s.Of(s.Height(48), s.Padding(0, 16), s.Gap(8), s.Radius(11), s.BorderWidth(0), s.FontSize(16), s.FontWeight(s.Semibold), s.Justify(s.Center))
	primary    = s.Of(button, s.Background(blue), s.TextColor(white), s.Hover(s.Background(blueHover)), s.Pressed(s.Background(blueDown)))
	subtle     = s.Of(button, s.Background(s.Hex("#223758")), s.TextColor(highlight), s.Hover(s.Background(s.Hex("#2b456e"))), s.Pressed(s.Background(raised)))
	ghost      = s.Of(button, s.Background(s.Transparent), s.TextColor(light), s.Hover(s.Background(hover)), s.Pressed(s.Background(line)))
)

func icon(image *ui.SVG, size int) {
	ui.Icon(image).Style(s.Width(size), s.Height(size))
}

func brand(color s.Color) {
	ui.Row().Style(s.Gap(10)).Children(func() {
		ui.Image(logo).Style(s.Width(37), s.Height(37))
		ui.Text("GoMeet").Style(s.FontWeight(s.Bold), s.FontSize(24), s.LetterSpacing(-.65), s.TextColor(color))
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
	ui.Row().Style(s.Gap(10), s.Height(48), s.Padding(0, 14), s.Radius(11), s.TextColor(light),
		s.Background(surface), s.BorderWidth(1), s.BorderColor(line),
		s.Hover(s.BorderColor(s.Hex("#64748e"))), s.FocusWithin(s.BorderColor(blue), s.BorderWidth(2), s.Padding(0, 13))).Children(func() {
		icon(image, 19)
		ui.TextInput(value).OnSubmit(enter).Label(name).Placeholder(placeholder).
			Style(s.Grow(1), s.MinWidth(0), s.Height(42), s.FontSize(15), s.TextColor(foreground), s.Background(surface), s.BorderWidth(0), s.Padding(0), s.Focused(s.BorderWidth(0)))
	})
}
