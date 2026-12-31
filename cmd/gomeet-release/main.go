// gomeet-release prepares complete, signed desktop releases from CI artifacts.
package main

import (
	"archive/zip"
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/gomeetbridge/release"
)

const appID = "io.github.ddy314.gomeet"

var commonFiles = []string{
	"Abseil-LICENSE.txt", "FFmpeg-LICENSE.txt", "Media.md", "NV-headers-LICENSE.txt",
	"OpenH264-LICENSE.txt", "WebRTC-Audio-Processing-LICENSE.txt",
}

type platform struct {
	target, archive, executable string
	files                       []string
}

var platforms = []platform{
	{"linux-amd64", "GoMeet-linux-x64.tar.gz", "gomeet", []string{
		"gomeet", "gomeet-aec.so", "gomeet-media.so", "libgomeet-pw.so", "libgomeet-gst.so", "libgomeet-v4l2.so",
	}},
	{"windows-amd64", "GoMeet-windows-x64.tar.gz", "GoMeet.exe", []string{
		"GoMeet.exe", "gomeet-aec.dll", "gomeet-camera.dll", "gomeet-dxgi.dll", "gomeet-media.dll", "gomeet-texture.dll",
		"libgcc_s_seh-1.dll", "libstdc++-6.dll", "libwebrtc-audio-processing-1-3.dll", "libwinpthread-1.dll",
	}},
}

func (p platform) entries() []string {
	return slices.Sorted(slices.Values(append(slices.Clone(commonFiles), p.files...)))
}

type options struct{ version, linux, windows, out string }

// Restrict release tags to complete semantic versions, without the v prefix.
var semver = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?(\+[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$`)

func validVersion(v string) bool {
	if !semver.MatchString(v) {
		return false
	}
	core, _, _ := strings.Cut(v, "+")
	_, pre, _ := strings.Cut(core, "-")
	for _, field := range strings.Split(pre, ".") {
		if len(field) > 1 && field[0] == '0' && strings.Trim(field, "0123456789") == "" {
			return false
		}
	}
	return true
}

func main() {
	if err := run(os.Args[1:], os.Getenv("GOMEET_UPDATE_KEY"), "scripts/update.pub"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, encodedKey, publicKeyPath string) error {
	var o options
	flags := flag.NewFlagSet("gomeet-release", flag.ContinueOnError)
	flags.StringVar(&o.version, "version", "", "release version without v")
	flags.StringVar(&o.linux, "linux", "", "complete Linux artifact directory")
	flags.StringVar(&o.windows, "windows", "", "complete Windows artifact directory")
	flags.StringVar(&o.out, "out", "", "release output directory")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || !validVersion(o.version) || o.linux == "" || o.windows == "" || o.out == "" {
		return errors.New("use -version 1.0.29 -linux dist/linux -windows dist/windows -out dist/release")
	}
	key, err := release.ParsePrivateKey(encodedKey)
	if err != nil {
		return errors.New("GOMEET_UPDATE_KEY must contain a base64 Ed25519 private key")
	}
	if !bytes.Equal(key, ed25519.NewKeyFromSeed(key.Seed())) {
		return errors.New("GOMEET_UPDATE_KEY contains an inconsistent Ed25519 private key")
	}
	publicData, err := os.ReadFile(publicKeyPath)
	if err != nil {
		return fmt.Errorf("read update public key: %w", err)
	}
	public, err := release.ParsePublicKey(string(publicData))
	if err != nil {
		return err
	}
	if !bytes.Equal(public, key.Public().(ed25519.PublicKey)) {
		return errors.New("GOMEET_UPDATE_KEY does not match the update public key")
	}
	return build(o, key, public)
}

func build(o options, key ed25519.PrivateKey, public ed25519.PublicKey) error {
	// All files are staged and verified before publishing any output file.
	stage, err := os.MkdirTemp("", "gomeet-release-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	var outputs []string
	for i, p := range platforms {
		source := o.linux
		if i == 1 {
			source = o.windows
		}
		snapshot := filepath.Join(stage, p.target)
		if err := snapshotFiles(source, snapshot, p.entries(), p.executable); err != nil {
			return fmt.Errorf("%s: %w", p.target, err)
		}
		archivePath := filepath.Join(stage, p.archive)
		if err := writeFile(archivePath, func(w io.Writer) error {
			return release.WriteArchive(w, snapshot, p.entries(), p.executable)
		}); err != nil {
			return err
		}
		archive, err := os.Open(archivePath)
		if err != nil {
			return err
		}
		hash := sha256.New()
		size, hashErr := io.Copy(hash, archive)
		closeErr := archive.Close()
		if hashErr != nil {
			return hashErr
		}
		if closeErr != nil {
			return closeErr
		}
		digest := hash.Sum(nil)
		statement := release.File{App: appID, Kind: "archive", Target: p.target, Version: o.version}
		signature := release.SignFile(key, statement, digest)
		if err := release.VerifyFile(public, statement, digest, signature); err != nil {
			return err
		}
		manifest := release.Manifest{
			Version: o.version, Date: time.Now().UTC().Format(time.RFC3339),
			URL:  "https://github.com/ddy314/gomeet/releases/download/v" + o.version + "/" + p.archive,
			Size: size, Signature: release.Sign(key, digest), Signature2: signature,
		}
		manifestName := "update-" + p.target + ".json"
		if err := writeFile(filepath.Join(stage, manifestName), func(w io.Writer) error {
			return json.NewEncoder(w).Encode(manifest)
		}); err != nil {
			return err
		}
		outputs = append(outputs, p.archive, manifestName)
		if i == 1 {
			const zipName = "GoMeet-windows-x64.zip"
			if err := writeFile(filepath.Join(stage, zipName), func(w io.Writer) error {
				return writeZip(w, snapshot, p.entries())
			}); err != nil {
				return err
			}
			outputs = append(outputs, zipName)
		}
	}
	if err := os.MkdirAll(o.out, 0o755); err != nil {
		return err
	}
	for _, name := range outputs {
		// Copy through a temporary file on the destination filesystem so each
		// published artifact is complete, including when /tmp is another disk.
		if err := publish(filepath.Join(stage, name), filepath.Join(o.out, name)); err != nil {
			return err
		}
	}
	return nil
}

func snapshotFiles(source, destination string, entries []string, executable string) error {
	source = filepath.Clean(source)
	info, err := os.Lstat(source)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("artifact input must be a directory, not a link")
	}
	root, err := os.OpenRoot(source)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := os.MkdirAll(destination, 0o755); err != nil {
		return err
	}
	for _, name := range entries {
		info, err := root.Lstat(name)
		if err != nil {
			return fmt.Errorf("required component %s: %w", name, err)
		}
		if !info.Mode().IsRegular() || info.Size() == 0 {
			return fmt.Errorf("required component %s must be a nonempty regular file", name)
		}
		f, err := root.Open(name)
		if err != nil {
			return err
		}
		opened, statErr := f.Stat()
		if statErr != nil || !os.SameFile(info, opened) {
			f.Close()
			return fmt.Errorf("required component %s changed while packaging", name)
		}
		mode := os.FileMode(0o644)
		if name == executable {
			mode = 0o755
		}
		out, err := os.OpenFile(filepath.Join(destination, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
		if err != nil {
			f.Close()
			return err
		}
		_, copyErr := io.Copy(out, f)
		readClose, writeClose := f.Close(), out.Close()
		for _, err := range []error{copyErr, readClose, writeClose} {
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func writeFile(name string, write func(io.Writer) error) error {
	f, err := os.Create(name)
	if err != nil {
		return err
	}
	writeErr, closeErr := write(f), f.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}

func writeZip(w io.Writer, dir string, entries []string) error {
	zw := zip.NewWriter(w)
	for _, name := range entries {
		f, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		info, err := f.Stat()
		if err != nil {
			f.Close()
			return err
		}
		hdr, err := zip.FileInfoHeader(info)
		if err != nil {
			f.Close()
			return err
		}
		hdr.Name, hdr.Method = name, zip.Deflate
		entry, err := zw.CreateHeader(hdr)
		if err == nil {
			_, err = io.Copy(entry, f)
		}
		closeErr := f.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return zw.Close()
}

func publish(source, destination string) error {
	f, err := os.CreateTemp(filepath.Dir(destination), ".gomeet-release-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	in, err := os.Open(source)
	if err != nil {
		f.Close()
		return err
	}
	_, copyErr := io.Copy(f, in)
	readClose, writeClose := in.Close(), f.Close()
	for _, err := range []error{copyErr, readClose, writeClose} {
		if err != nil {
			return err
		}
	}
	if err := os.Chmod(f.Name(), 0o644); err != nil {
		return err
	}
	return os.Rename(f.Name(), destination)
}
