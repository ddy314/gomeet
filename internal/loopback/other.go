//go:build !linux && !windows

package loopback

import (
	"context"
	"errors"
)

func Stream(context.Context, func([]float32)) error {
	return errors.New("当前系统不支持电脑声音共享")
}
