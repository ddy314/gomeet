package meeting

import "sync/atomic"

// Level is a gain offset in percentage points. The zero value preserves
// the original signal, including when loading a pre-volume settings file.
type Level int32

func AtPercent(percent int) Level { return Level(min(200, max(0, percent)) - 100) }
func (l Level) Percent() int      { return int(min(100, max(-100, l))) + 100 }

type Levels struct {
	// Per-source trims are applied locally before the master output level.
	Voices Level `json:"voicesOffset,omitzero"`
	Shared Level `json:"sharedOffset,omitzero"`
	Input  Level `json:"inputOffset,omitzero"`
	Output Level `json:"outputOffset,omitzero"`
}

// SetLevels works on live PCM. Dragging a slider doesn't enqueue room
// commands, touch system volume or cause a device to reopen.
func (s *Session) SetLevels(levels Levels) {
	s.input.value.Store(int32(levels.Input))
	s.mixer.output.value.Store(int32(levels.Output))
	s.mixer.voices.value.Store(int32(levels.Voices))
	s.mixer.shared.value.Store(int32(levels.Shared))
}

type gain struct{ value atomic.Int32 }

func (g *gain) factor() float32 { return float32(Level(g.value.Load()).Percent()) / 100 }

func (g *gain) apply(samples []float32) {
	f := g.factor()
	if f == 1 {
		return
	}
	for i, v := range samples {
		samples[i] = scale(v, f)
	}
}

func scale(v, factor float32) float32 {
	return limitSample(v*factor, factor > 1)
}

// A soft knee on boosts keeps loud peaks from clipping abruptly, without
// changing speech below the knee or adding any look-ahead delay.
func limitSample(v float32, boosted bool) float32 {
	const knee = 0.875
	if boosted {
		if v > knee {
			return 1 - (1-knee)*(1-knee)/(v+1-2*knee)
		}
		if v < -knee {
			return -1 + (1-knee)*(1-knee)/(-v+1-2*knee)
		}
	}
	return min(1, max(-1, v))
}
