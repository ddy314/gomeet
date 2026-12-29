package vcodec

import (
	"os"

	"golang.org/x/sys/unix"
)

// An anonymous socket pair avoids a context switch for every few KiB on
// hosts with small pipe quotas. It has no address or external listener.
func rawPipe() (*os.File, *os.File, error) {
	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return os.Pipe()
	}
	return os.NewFile(uintptr(pair[0]), "video-reader"), os.NewFile(uintptr(pair[1]), "video-writer"), nil
}
