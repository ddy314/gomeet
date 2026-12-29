package voice

import (
	_ "embed"
	"encoding/binary"
	"math"
	"sync"

	"github.com/ddy314/gomeet/internal/voice/cpu"
)

//go:embed ssm.bin
var ssmModel []byte

const filmOffset = cpu.SpeakerParameters
const stackOffset = filmOffset + cpu.FiLMParameters

// Enrollment only needs the small speaker encoder. Leave the much larger
// recurrent weights cold until a stream explicitly requests them.
func loadSSM(start, end int) []float32 {
	if len(ssmModel) != 4*(stackOffset+cpu.SSMParameters) {
		panic("bad embedded SSM weights")
	}
	w := make([]float32, end-start)
	for i := range w {
		w[i] = math.Float32frombits(binary.LittleEndian.Uint32(ssmModel[4*(start+i):]))
	}
	return w
}

var speakerWeights = sync.OnceValue(func() []float32 { return loadSSM(0, filmOffset) })
var filmWeights = sync.OnceValue(func() []float32 { return loadSSM(filmOffset, stackOffset) })
var recurrentWeights = sync.OnceValue(func() []float32 { return loadSSM(stackOffset, stackOffset+cpu.SSMParameters) })

func (p *Profile) encodeSpeaker() [128]float32 {
	var refs [9][64]float32
	refs[0] = p.Shape
	for i := range p.Templates {
		refs[1+i] = p.Shape
		if p.Version == 2 {
			refs[1+i] = p.Templates[i]
		}
	}
	return cpu.Speaker(speakerWeights(), &refs)
}

type ssmStream struct {
	state   [1024]float32
	film    *[2048]float32
	prev    [160]complex64
	prevAmp [64]float32
	worker  *ssmWorker
}

func (m *ssmStream) condition(p *Profile) {
	film := new([2048]float32)
	if p != nil {
		embedding := p.Embedding
		if embedding == [128]float32{} {
			embedding = p.encodeSpeaker()
		}
		*film = cpu.FiLM(filmWeights(), &embedding)
	}
	// Immutable for in-flight GPU work. New conditioning also changes
	// the input projection, so don't carry a former speaker's state over.
	m.film = film
	clear(m.state[:])
	if m.worker != nil {
		m.worker.dirty = true
	}
}

// SelectModel can change the enhancer between packets without losing
// samples in the overlap-add window or restarting a microphone.
func (s *Stream) SelectModel(ssm, gpu bool) {
	if ssm != (s.ssm != nil) {
		s.Close()
		if ssm {
			s.ssm = new(ssmStream)
			s.ssm.condition(s.profile)
		} else {
			s.ssm = nil
		}
	}
	s.SetGPU(gpu)
}

// Neighboring spectra share half a window. Provide the complex normalized
// correlation within each band, including the actual inter-hop phase.
func (m *ssmStream) phase(bins *[size]complex64, powers *[64]float32, out []float32) {
	var cross [64]complex64
	for j, old := range m.prev {
		k := j + 1
		cross[bandOf[k]] += bins[k] * complex(real(old), -imag(old))
		m.prev[j] = bins[k]
	}
	for b, xy := range cross {
		a := float32(math.Sqrt(float64(powers[b])))
		d := max(a*m.prevAmp[b], 1e-10)
		out[b], out[64+b] = real(xy)/d, imag(xy)/d
		m.prevAmp[b] = a
	}
}

func (s *Stream) applySSM(frame *[2 * hop]float32, inputs *[2][640]float32, powers *[2][64]float32, bins *[2][size]complex64) {
	var x [2][768]float32
	for h := range x {
		copy(x[h][:], inputs[h][:])
		s.ssm.phase(&bins[h], &powers[h], x[h][640:])
	}
	masks := s.inferSSM(&x)
	for h := range masks {
		s.gains(&powers[h], &masks[h], &inputs[h])
		s.spec.synthesizeComplex(frame[h*hop:], &bins[h], &s.gain, masks[h][64:])
	}
}
