//go:build (linux || windows) && amd64

package aec

import (
	"os"
	"path/filepath"
	"sync"

	"github.com/ebitengine/purego"
)

// The client owns this library for the process lifetime. Only load our
// versioned bridge beside the executable, never from PATH or the cwd.
var load = sync.OnceValue(func() *api {
	exe, err := os.Executable()
	if err != nil {
		return nil
	}
	symbol, closeLib, err := openLibrary(filepath.Dir(exe))
	if err != nil {
		return nil
	}
	f := new(api)
	for name, dst := range map[string]any{
		"gm_aec_create_v1":  &f.create,
		"gm_aec_process_v1": &f.process,
		"gm_aec_free_v1":    &f.free,
	} {
		addr, err := symbol(name)
		if err != nil || addr == 0 {
			closeLib()
			return nil
		}
		purego.RegisterFunc(dst, addr)
	}
	return f
})
