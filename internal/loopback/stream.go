// Package loopback captures other applications' playback, excluding GoMeet.
package loopback

import "context"

// Capture emits mono 48 kHz PCM valid for the duration of each call.
type Capture func(context.Context, func([]float32)) error
