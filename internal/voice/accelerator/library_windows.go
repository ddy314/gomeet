//go:build amd64

package accelerator

import "golang.org/x/sys/windows"

type library windows.Handle

func loadLibrary() (library, error) {
	h, err := windows.LoadLibraryEx("OpenCL.dll", 0, windows.LOAD_LIBRARY_SEARCH_SYSTEM32)
	return library(h), err
}

func (h library) lookup(name string) (uintptr, error) {
	return windows.GetProcAddress(windows.Handle(h), name)
}
func (h library) close() { _ = windows.FreeLibrary(windows.Handle(h)) }
