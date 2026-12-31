//go:build amd64

package aec

import (
	"golang.org/x/sys/windows"
	"path/filepath"
)

func openLibrary(dir string) (func(string) (uintptr, error), func(), error) {
	h, err := windows.LoadLibraryEx(filepath.Join(dir, "gomeet-aec.dll"), 0, windows.LOAD_LIBRARY_SEARCH_DLL_LOAD_DIR|windows.LOAD_LIBRARY_SEARCH_SYSTEM32)
	return func(name string) (uintptr, error) { return windows.GetProcAddress(h, name) }, func() { _ = windows.FreeLibrary(h) }, err
}
