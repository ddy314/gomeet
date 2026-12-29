// Package loopback captures other applications' playback, excluding GoMeet.
package loopback

import (
	"context"
	"errors"
)

// Capture emits mono 48 kHz PCM valid for the duration of each call.
type Capture func(context.Context, func([]float32)) error

// Only return known messages to the meeting UI. Backend errors can contain
// device names, command output and information about other applications.
type hint string

func (h hint) Error() string { return string(h) }

func Hint(err error) string {
	var h hint
	if errors.As(err, &h) {
		return string(h)
	}
	return "无法单独采集其他应用的声音"
}
