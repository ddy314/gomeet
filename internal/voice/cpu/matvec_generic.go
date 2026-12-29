//go:build !amd64 || purego

package cpu

func matVec(w, x0, x1, y0, y1 []float32) {
	matVecGo(w, x0, x1, y0, y1)
}
