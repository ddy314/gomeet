//go:build !purego

package cpu

import "golang.org/x/sys/cpu"

func matVec(w, x0, x1, y0, y1 []float32) {
	// The kernel has no tail loops. Keep future layer sizes safe as well.
	if cpu.X86.HasAVX2 && cpu.X86.HasFMA && len(x0)%8 == 0 && len(y0)%4 == 0 {
		matVecAVX2(&w[0], &x0[0], &x1[0], &y0[0], &y1[0], len(x0), len(y0))
		return
	}
	matVecGo(w, x0, x1, y0, y1)
}

//go:noescape
func matVecAVX2(w, x0, x1, y0, y1 *float32, cols, rows int)

func recurrence(a, decay, c, state *[1024]float32, film *[2048]float32) {
	if cpu.X86.HasAVX2 {
		recurrenceAVX2(a, decay, c, state, film)
		return
	}
	recurrenceGo(a, decay, c, state, film)
}

//go:noescape
func recurrenceAVX2(a, decay, c, state *[1024]float32, film *[2048]float32)
