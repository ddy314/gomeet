//go:build !windows || !amd64

package vcodec

import (
	"context"
	"errors"
	"image"
)

func encodeDXGI(context.Context, Options, int, image.Point, func([]byte)) error {
	return errors.New("DXGI capture requires Windows x64")
}
