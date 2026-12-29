//go:build !windows && !linux

package vcodec

import "os"

func rawPipe() (*os.File, *os.File, error) { return os.Pipe() }
