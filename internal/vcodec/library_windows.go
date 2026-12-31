package vcodec

import "golang.org/x/sys/windows"

func mediaLibrary(path string) (uintptr, error) {
	h, err := windows.LoadLibraryEx(path+".dll", 0, windows.LOAD_LIBRARY_SEARCH_DLL_LOAD_DIR|windows.LOAD_LIBRARY_SEARCH_SYSTEM32)
	return uintptr(h), err
}
func mediaSymbol(h uintptr, s string) (uintptr, error) {
	return windows.GetProcAddress(windows.Handle(h), s)
}
