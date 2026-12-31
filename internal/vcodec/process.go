// Package vcodec encodes and decodes H.264 with an optional CLI compatibility path.
package vcodec

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Path prefers FFmpeg shipped beside GoMeet, then the user's PATH.
func Path() string {
	name := "ffmpeg"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if exe, err := os.Executable(); err == nil {
		if sibling, err := exec.LookPath(filepath.Join(filepath.Dir(exe), name)); err == nil {
			return sibling
		}
	}
	path, err := exec.LookPath(name)
	if err != nil {
		return ""
	}
	return path
}

func Available() bool { return nativeMedia() != nil || Path() != "" }

func command(ctx context.Context, path string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, path, append([]string{"-nostdin", "-hide_banner"}, args...)...)
	hideWindow(cmd)
	return cmd
}

// Keep exactly one packet per submitted frame. Older FFmpeg accepts only
// -vsync, and newer builds have removed it in favor of -fps_mode.
var passThrough = sync.OnceValue(func() []string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	help, err := command(ctx, Path(), "-h", "long").CombinedOutput()
	if err == nil && !bytes.Contains(help, []byte("-fps_mode")) && bytes.Contains(help, []byte("-vsync")) {
		return []string{"-vsync", "0"}
	}
	return []string{"-fps_mode", "passthrough"}
})

// A broken input can generate an unbounded number of FFmpeg diagnostics.
type diagnostics struct{ buf bytes.Buffer }

func (d *diagnostics) Write(p []byte) (int, error) {
	if remain := 4096 - d.buf.Len(); remain > 0 {
		d.buf.Write(p[:min(len(p), remain)])
	}
	return len(p), nil
}

type feeder func(context.Context, io.Writer) error

func run(ctx context.Context, path string, args []string, feed feeder, drain func(io.Reader) error) error {
	return runVideo(ctx, path, args, feed, drain, false)
}

func runVideo(ctx context.Context, path string, args []string, feed feeder, drain func(io.Reader) error, rawOutput bool) error {
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := command(child, path, args...)
	var log diagnostics
	cmd.Stderr = &log
	// Use the larger channel only on the raw side of FFmpeg. Close
	// our copy of each child descriptor immediately so EOF and broken
	// pipes still wake the reader and writer on process failure.
	output := os.Pipe
	if rawOutput {
		output = rawPipe
	}
	out, stdout, err := output()
	if err != nil {
		return err
	}
	defer out.Close()
	cmd.Stdout = stdout
	var stdin, in *os.File
	if feed != nil {
		input := rawPipe
		if rawOutput {
			input = os.Pipe
		}
		stdin, in, err = input()
		if err != nil {
			stdout.Close()
			return err
		}
		cmd.Stdin = stdin
	}
	err = cmd.Start()
	stdout.Close()
	if stdin != nil {
		stdin.Close()
	}
	if err != nil {
		if in != nil {
			in.Close()
		}
		return err
	}
	done := make(chan error, 1)
	if feed != nil {
		go func() {
			err := feed(child, in)
			in.Close()
			done <- err
		}()
	}
	readErr := drain(out)
	if readErr != nil {
		cancel()
	}
	waitErr := cmd.Wait()
	cancel() // also wake a producer waiting for its next frame after a process error
	var writeErr error
	if feed != nil {
		writeErr = <-done
	}
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case readErr != nil:
		return readErr
	case waitErr != nil:
		return fmt.Errorf("ffmpeg: %w: %s", waitErr, strings.TrimSpace(log.buf.String()))
	default:
		return writeErr
	}
}
