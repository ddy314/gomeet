package vcodec

import (
	"os"
	"syscall"
)

// Request a larger anonymous pipe only for the raw pixel stream. Leave
// compressed video pipes small so a slow peer still applies backpressure.
func rawPipe() (*os.File, *os.File, error) {
	var r, w syscall.Handle
	if err := syscall.CreatePipe(&r, &w, nil, 256<<10); err != nil {
		return os.Pipe()
	}
	return os.NewFile(uintptr(r), "video-reader"), os.NewFile(uintptr(w), "video-writer"), nil
}
