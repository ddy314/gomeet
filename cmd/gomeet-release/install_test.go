package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Exercise the signed CLI output through the real updater inside a running
// portable executable. All installation paths and keys belong to this test.
func TestRunningApplicationUpdate(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "windows" || runtime.GOARCH != "amd64" {
		t.Skip("desktop releases target Linux and Windows amd64")
	}
	f := prepare(t)
	p, source := platforms[0], f.linux
	if runtime.GOOS == "windows" {
		p, source = platforms[1], f.windows
	}
	installed := filepath.Join(t.TempDir(), "portable")
	if err := os.Mkdir(installed, 0o755); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(installed, p.executable)
	public, err := os.ReadFile(f.public)
	if err != nil {
		t.Fatal(err)
	}
	flags := "-X github.com/egoist/mygo.production=1 -X github.com/egoist/mygo.packageVersion=1.0.28" +
		" -X github.com/egoist/mygo.packageIdentifier=" + appID +
		" -X github.com/egoist/mygo.packageUpdateFeed=https://unused.invalid/update.json" +
		" -X github.com/egoist/mygo.packageUpdateKey=" + strings.TrimSpace(string(public))
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	build := exec.CommandContext(ctx, "go", "build", "-tags", "mygo_updates", "-ldflags", flags, "-o", exe, "./testdata/updater")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build updater fixture: %v\n%s", err, output)
	}
	old, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	updated := append(bytes.Clone(old), []byte("\nupdated\n")...)
	if err := os.WriteFile(filepath.Join(source, p.executable), updated, 0o755); err != nil {
		t.Fatal(err)
	}
	config := []byte(`{"server":"private-test-profile"}`)
	if err := os.WriteFile(filepath.Join(installed, "client.json"), config, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run(f.args(), f.key, f.public); err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(), "APPIMAGE=", "XDG_DATA_HOME="+filepath.Join(installed, "data"), "HOME="+installed, "USERPROFILE="+installed, "APPDATA="+filepath.Join(installed, "config"), "LOCALAPPDATA="+filepath.Join(installed, "local"))
	for _, args := range [][]string{{filepath.Join(f.out, "update-"+p.target+".json"), filepath.Join(f.out, p.archive)}, {"probe"}} {
		cmd := exec.CommandContext(ctx, exe, args...)
		cmd.Dir, cmd.Env = installed, env
		output, err := cmd.CombinedOutput()
		want := "installed"
		if args[0] == "probe" {
			want = "updated"
		}
		if err != nil || string(output) != want {
			t.Fatalf("%s: %v\n%s", want, err, output)
		}
	}
	got, err := os.ReadFile(exe)
	if err != nil || !bytes.Equal(got, updated) {
		t.Fatal("installed executable differs from the signed release", err)
	}
	for _, name := range p.entries() {
		if _, err := os.Stat(filepath.Join(installed, name)); err != nil {
			t.Fatalf("component %s not installed: %v", name, err)
		}
	}
	got, err = os.ReadFile(filepath.Join(installed, "client.json"))
	if err != nil || !bytes.Equal(got, config) {
		t.Fatal("client.json was changed", err)
	}
}
