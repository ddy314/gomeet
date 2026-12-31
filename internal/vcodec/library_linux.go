package vcodec

import "github.com/ebitengine/purego"

func mediaLibrary(path string) (uintptr, error) {
	return purego.Dlopen(path+".so", purego.RTLD_NOW|purego.RTLD_LOCAL)
}
func mediaSymbol(h uintptr, s string) (uintptr, error) { return purego.Dlsym(h, s) }
