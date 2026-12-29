package meeting

import (
	"context"
	"errors"
	"time"

	"github.com/ddy314/gomeet/internal/voice"
	"github.com/egoist/mygo/plugins/audiocapture"
)

const (
	EnrollMinimum = 8
	EnrollTarget  = 60
)

type EnrollProgress struct {
	Seconds  int
	Speaking bool
}

// EnrollVoice is an explicit, local recording. It has no track, room or
// network connection. Feed frames directly to the feature accumulator.
func EnrollVoice(ctx context.Context, deviceID string, finish <-chan struct{}, progress func(EnrollProgress)) (*voice.Profile, error) {
	return enrollVoice(ctx, deviceID, finish, progress, nil)
}

func enrollVoice(ctx context.Context, deviceID string, finish <-chan struct{}, progress func(EnrollProgress), backend audiocapture.Backend) (*voice.Profile, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rec, err := openMicrophone(backend, deviceID)
	if err != nil {
		return nil, errors.New("无法打开麦克风，请检查权限和输入设备")
	}
	defer rec.Close()
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	var enrollment voice.Enrollment
	var frame [frameSize]float32
	const fps = int(time.Second / frameTime)
	valid := 0
	complete := func() (*voice.Profile, error) {
		if valid < EnrollMinimum*fps {
			return nil, errors.New("有效语音不足 8 秒，请在安静处重新录制")
		}
		return enrollment.Profile()
	}
	for i := 1; i <= 180*fps; i++ {
		if ctx.Err() != nil {
			break
		}
		select {
		case <-finish:
			return complete()
		default:
		}
		for pos := 0; pos < frameSize; {
			n, err := rec.ReadFloat32(ctx, frame[pos:])
			if ctx.Err() == context.DeadlineExceeded {
				return complete()
			}
			if err != nil || n <= 0 || ctx.Err() != nil {
				return nil, errors.New("麦克风录制中断，请检查输入设备")
			}
			pos += n
		}
		speaking := enrollment.Add(&frame)
		if speaking {
			valid++
		}
		if progress != nil && (i%4 == 0 || valid == EnrollTarget*fps) {
			progress(EnrollProgress{valid / fps, speaking})
		}
		if valid >= EnrollTarget*fps {
			break
		}
	}
	if ctx.Err() == context.Canceled {
		return nil, ctx.Err()
	}
	return complete()
}
