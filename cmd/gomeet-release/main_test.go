package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/gomeetbridge/release"
)

type fixture struct {
	options
	key, public string
}

func prepare(t *testing.T) fixture {
	t.Helper()
	dir := t.TempDir()
	f := fixture{options: options{"1.0.29", filepath.Join(dir, "linux"), filepath.Join(dir, "windows"), filepath.Join(dir, "out")}}
	pub, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	f.key = base64.StdEncoding.EncodeToString(private)
	f.public = filepath.Join(dir, "update.pub")
	if err := os.WriteFile(f.public, []byte(base64.StdEncoding.EncodeToString(pub)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for i, p := range platforms {
		dest := f.linux
		if i == 1 {
			dest = f.windows
		}
		if err := os.Mkdir(dest, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, name := range p.entries() {
			if err := os.WriteFile(filepath.Join(dest, name), []byte("component "+name), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		for _, name := range []string{"client.json", "settings.json", "server.json", "unapproved.dll"} {
			if err := os.WriteFile(filepath.Join(dest, name), []byte("PRIVATE-CONTENT-MUST-NOT-BE-PUBLISHED"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	return f
}

func (f fixture) args() []string {
	return []string{"-version", f.version, "-linux", f.linux, "-windows", f.windows, "-out", f.out}
}

func TestReleaseArtifacts(t *testing.T) {
	f := prepare(t)
	if err := run(f.args(), f.key, f.public); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(f.out)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	want := []string{"GoMeet-linux-x64.tar.gz", "GoMeet-windows-x64.tar.gz", "GoMeet-windows-x64.zip", "update-linux-amd64.json", "update-windows-amd64.json"}
	if !slices.Equal(names, want) {
		t.Fatalf("outputs %v, want %v", names, want)
	}
	publicBytes, _ := os.ReadFile(f.public)
	public, err := release.ParsePublicKey(string(publicBytes))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range platforms {
		data, err := os.ReadFile(filepath.Join(f.out, p.archive))
		if err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256(data)
		manifestBytes, err := os.ReadFile(filepath.Join(f.out, "update-"+p.target+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var manifest release.Manifest
		if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
			t.Fatal(err)
		}
		if manifest.Version != f.version || manifest.Size != int64(len(data)) || manifest.Date == "" || manifest.URL != "https://github.com/ddy314/gomeet/releases/download/v1.0.29/"+p.archive {
			t.Fatalf("invalid manifest %+v", manifest)
		}
		statement := release.File{App: appID, Kind: "archive", Target: p.target, Version: f.version}
		if err := release.VerifyFile(public, statement, digest[:], manifest.Signature2); err != nil {
			t.Fatal(err)
		}
		legacy, err := base64.StdEncoding.DecodeString(manifest.Signature)
		if err != nil || !ed25519.Verify(public, digest[:], legacy) {
			t.Fatal("legacy signature failed", err)
		}
		statement.Version = "1.0.30"
		if release.VerifyFile(public, statement, digest[:], manifest.Signature2) == nil {
			t.Fatal("signature accepted the wrong version")
		}
		statement.Version, statement.Target = f.version, "other-platform"
		if release.VerifyFile(public, statement, digest[:], manifest.Signature2) == nil {
			t.Fatal("signature accepted the wrong target")
		}
		gz, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		tr := tar.NewReader(gz)
		var got []string
		for {
			hdr, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(tr)
			if err != nil || string(body) != "component "+hdr.Name || hdr.Typeflag != tar.TypeReg {
				t.Fatal("invalid archive entry", hdr, err)
			}
			mode := int64(0o644)
			if hdr.Name == p.executable {
				mode = 0o755
			}
			if hdr.Mode != mode {
				t.Fatalf("%s mode %o, want %o", hdr.Name, hdr.Mode, mode)
			}
			got = append(got, hdr.Name)
		}
		gz.Close()
		if !slices.Equal(got, p.entries()) {
			t.Fatalf("%s entries %v", p.archive, got)
		}
	}
	zr, err := zip.OpenReader(filepath.Join(f.out, "GoMeet-windows-x64.zip"))
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	var got []string
	for _, file := range zr.File {
		stream, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(stream)
		stream.Close()
		if err != nil || string(data) != "component "+file.Name {
			t.Fatal("invalid zip entry", file.Name, err)
		}
		got = append(got, file.Name)
	}
	if !slices.Equal(got, platforms[1].entries()) {
		t.Fatal("zip entries", got)
	}
}

func TestReleaseRejectsIncompleteArtifacts(t *testing.T) {
	for _, kind := range []string{"missing", "empty", "directory", "symlink", "linked-input"} {
		t.Run(kind, func(t *testing.T) {
			f := prepare(t)
			// Fail on Windows after the Linux package has already been staged.
			name := filepath.Join(f.windows, "GoMeet.exe")
			if kind == "linked-input" {
				link := f.windows + "-link"
				if err := os.Symlink(f.windows, link); err != nil {
					t.Skip(err)
				}
				f.windows = link + string(filepath.Separator)
			} else {
				if err := os.Remove(name); err != nil {
					t.Fatal(err)
				}
				switch kind {
				case "empty":
					if err := os.WriteFile(name, nil, 0o644); err != nil {
						t.Fatal(err)
					}
				case "directory":
					if err := os.Mkdir(name, 0o755); err != nil {
						t.Fatal(err)
					}
				case "symlink":
					if err := os.Symlink(filepath.Join(f.windows, "client.json"), name); err != nil {
						t.Skip(err)
					}
				}
			}
			if err := run(f.args(), f.key, f.public); err == nil {
				t.Fatal("accepted incomplete artifact")
			}
			if _, err := os.Stat(f.out); !os.IsNotExist(err) {
				t.Fatal("published output after failed artifact validation", err)
			}
		})
	}
}

func TestReleaseRequiresMatchingKey(t *testing.T) {
	f := prepare(t)
	_, other, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	malformed, _ := base64.StdEncoding.DecodeString(f.key)
	malformed[0] ^= 1
	for _, key := range []string{"", "not-base64", base64.StdEncoding.EncodeToString([]byte("short")), base64.StdEncoding.EncodeToString(other), base64.StdEncoding.EncodeToString(malformed)} {
		if err := run(f.args(), key, f.public); err == nil || strings.Contains(err.Error(), key) && key != "" {
			t.Fatal("missing key rejection or exposed secret")
		}
	}
	if _, err := os.Stat(f.out); !os.IsNotExist(err) {
		t.Fatal("published output after key mismatch", err)
	}
}

func TestReleaseVersions(t *testing.T) {
	for _, v := range []string{"1.0.29", "0.0.0", "1.2.3-beta.1", "1.2.3+build.4", "1.2.3-rc.1+build"} {
		if !validVersion(v) {
			t.Errorf("rejected valid version %q", v)
		}
	}
	for _, v := range []string{"", "v1.0.29", "1.0", "01.0.29", "1.0.29-01", "1.0.29/other", "1.0.29\n", "1.0.29?x", "1.0.29#x"} {
		if validVersion(v) {
			t.Errorf("accepted invalid version %q", v)
		}
	}
}
