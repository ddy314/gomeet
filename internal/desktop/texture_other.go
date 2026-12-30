//go:build !windows || (!amd64 && !arm64)

package desktop

import "github.com/ddy314/gomeet/internal/meeting"

func (*player) attachTexture(*meeting.Picture) {}
