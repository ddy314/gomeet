package capture

import (
	"context"
	"errors"
	"os"

	"github.com/ddy314/gomeet/internal/vcodec"
)

// A Direct session keeps the desktop's choice across encoder restarts.
// Only compressed units cross the Go boundary. The caller stops one
// encoder before requesting a new size or releasing the capture session.
type Direct interface {
	Encode(context.Context, vcodec.Options, func([]byte)) error
	Close()
}

// ErrFallback is only for paths that can safely reuse the exact source.
// In particular, never reopen a chooser following a portal cancellation.
var ErrFallback = errors.New("use native frame capture")

func OpenDirect(ctx context.Context, src Source) (Direct, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if os.Getenv("GOMEET_SCREEN_CAPTURE") == "compat" {
		return nil, nil
	}
	return openDirect(ctx, src)
}
