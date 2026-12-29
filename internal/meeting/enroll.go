package meeting

import (
	"context"
	"errors"
	"time"

	"github.com/ddy314/gomeet/internal/voice"
	"github.com/egoist/mygo/plugins/audiocapture"
)

// EnrollVoice is an explicit, local recording. It has no track, room or
// network connection. Feed frames directly to the feature accumulator.
func EnrollVoice(ctx context.Context, deviceID string, progress func(int)) (*voice.Profile, error) {
	return enrollVoice(ctx, deviceID, progress, nil)
}

func enrollVoice(ctx context.Context, deviceID string, progress func(int), backend audiocapture.Backend) (*voice.Profile, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rec, err := openMicrophone(backend, deviceID)
	if err != nil {
		return nil, errors.New("无法打开麦克风，请检查权限和输入设备")
	}
	defer rec.Close()
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	var enrollment voice.Enrollment
	var frame [frameSize]float32
	const frames = 8 * time.Second / frameTime
	for i := 1; i <= int(frames); i++ {
		for pos := 0; pos < frameSize; {
			n, err := rec.ReadFloat32(ctx, frame[pos:])
			if err != nil || n <= 0 || ctx.Err() != nil {
				return nil, errors.New("麦克风录制中断，请检查输入设备")
			}
			pos += n
		}
		enrollment.Add(&frame)
		if progress != nil && i%4 == 0 {
			progress(i / 4)
		}
	}
	return enrollment.Profile()
}
