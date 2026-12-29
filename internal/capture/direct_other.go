//go:build !linux && (!windows || (!amd64 && !arm64))

package capture

import "context"

func openDirect(context.Context, Source) (Direct, error) { return nil, nil }
