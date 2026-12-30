//go:build !amd64 || purego

package cpu

func matVec(w, x0, x1, y0, y1 []float32) {
	matVecGo(w, x0, x1, y0, y1)
}

func recurrence(a, decay, c, state *[1024]float32, film *[2048]float32) {
	recurrenceGo(a, decay, c, state, film)
}
