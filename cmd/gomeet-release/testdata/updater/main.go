package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo"
)

type source struct {
	manifest, archive string
	tampered          bool
}

func (s source) Manifest(context.Context, bool) (io.ReadCloser, error) {
	return os.Open(s.manifest)
}

func (s source) Open(context.Context, string) (io.ReadCloser, error) {
	data, err := os.ReadFile(s.archive)
	if err != nil {
		return nil, err
	}
	if s.tampered {
		data[len(data)-1] ^= 1
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}

func main() {
	exe, err := os.Executable()
	must(err)
	if os.Args[1] == "probe" {
		data, err := os.ReadFile(exe)
		must(err)
		if !bytes.HasSuffix(data, []byte("\nupdated\n")) {
			panic("restarted executable was not updated")
		}
		fmt.Print("updated")
		return
	}
	old, err := os.ReadFile(exe)
	must(err)
	config := filepath.Join(filepath.Dir(exe), "client.json")
	before, err := os.ReadFile(config)
	must(err)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, tampered := range []bool{true, false} {
		mygo.Updater.SetSource(source{os.Args[1], os.Args[2], tampered})
		update, err := mygo.Updater.Check(ctx)
		must(err)
		if update == nil {
			panic("no update offered")
		}
		err = update.Install(ctx, nil)
		if tampered {
			if err == nil || !strings.Contains(err.Error(), "not signed") {
				panic(fmt.Sprintf("tampered update must fail signature verification: %v", err))
			}
			after, readErr := os.ReadFile(exe)
			must(readErr)
			if !bytes.Equal(old, after) {
				panic("tampered update changed the executable")
			}
		} else {
			must(err)
		}
		after, err := os.ReadFile(config)
		must(err)
		if !bytes.Equal(before, after) {
			panic("update changed client.json")
		}
	}
	fmt.Print("installed")
}
