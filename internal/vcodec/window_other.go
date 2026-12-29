//go:build !windows

package vcodec

import "os/exec"

func hideWindow(*exec.Cmd) {}
