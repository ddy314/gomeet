//go:build amd64 && !android

package accelerator

import "github.com/ebitengine/purego"

type library uintptr

func loadLibrary() (library, error) {
	h, err := purego.Dlopen("libOpenCL.so.1", purego.RTLD_NOW|purego.RTLD_LOCAL)
	return library(h), err
}

func (h library) lookup(name string) (uintptr, error) { return purego.Dlsym(uintptr(h), name) }
func (h library) close()                              { _ = purego.Dlclose(uintptr(h)) }
