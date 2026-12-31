//go:build amd64

package aec

import (
	"github.com/ebitengine/purego"
	"path/filepath"
)

func openLibrary(dir string) (func(string) (uintptr, error), func(), error) {
	h, err := purego.Dlopen(filepath.Join(dir, "gomeet-aec.so"), purego.RTLD_NOW|purego.RTLD_LOCAL)
	return func(name string) (uintptr, error) { return purego.Dlsym(h, name) }, func() { _ = purego.Dlclose(h) }, err
}
