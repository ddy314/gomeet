// Package gomeetbridge is a local GoMeet extension for the pinned MyGo
// version. Keep this dependency on MyGo internals in one module until
// ui/video exposes a public PictureDMABUF like its PictureD3D11.
package gomeetbridge

import (
	"github.com/egoist/mygo/internal/gpu/vulkan"
	"github.com/egoist/mygo/internal/scene"
	"github.com/egoist/mygo/internal/videobridge"
	"github.com/egoist/mygo/ui"
)

func Modifiers() []uint64 { return vulkan.NV12Modifiers() }

type Holder interface {
	Hold()
	Release()
}

func surface(d [7]uint64, id uint64, h int, holder Holder) *scene.Surface {
	b := &scene.DMABUF{ID: id, Modifier: d[0], Holder: holder}
	for i := range 2 {
		b.Planes[i] = scene.DMABUFPlane{FD: int(d[i*3+1]), Offset: uint32(d[i*3+2]), Stride: uint32(d[i*3+3])}
	}
	m := ui.BT709
	if h < 720 {
		m = ui.BT601
	}
	return &scene.Surface{Format: scene.SurfaceNV12, Matrix: scene.YUVMatrix(m), DMABUF: b}
}
func Picture(d [7]uint64, id uint64, w, h int, holder Holder, fallback func([]byte) []byte) ui.VideoPicture {
	s := surface(d, id, h, holder)
	return videobridge.New(&videobridge.Picture{Surface: s, W: w, H: h, RGBA: fallback}).(ui.VideoPicture)
}

// Probe draws one imported frame offscreen. Only diagnostic tests read
// the rendered pixels back to verify the shader actually sampled the image.
func Probe(d [7]uint64, w, h int, holder Holder) ([]byte, error) {
	o, err := vulkan.NewOffscreen()
	if err != nil {
		return nil, err
	}
	defer o.Release()
	img := scene.NewImageRGBA(w, h, nil)
	img.Surface = surface(d, 1, h, holder)
	r := scene.Rect{W: float32(w), H: float32(h)}
	return o.Render(&scene.Scene{Width: w, Height: h, Images: []*scene.Image{img}, Ops: []scene.Op{{Kind: scene.OpImage, Rect: r, ImageIdx: 1, Src: r}}})
}
