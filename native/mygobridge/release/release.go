// Package release exposes MyGo's update archive and signature formats to the
// GoMeet release command without duplicating the framework's implementation.
package release

import (
	"crypto/ed25519"
	"io"

	"github.com/egoist/mygo/internal/update"
)

type Manifest = update.Manifest
type File = update.File

func ParsePrivateKey(s string) (ed25519.PrivateKey, error) { return update.ParsePrivateKey(s) }
func ParsePublicKey(s string) (ed25519.PublicKey, error)   { return update.ParsePublicKey(s) }
func Sign(key ed25519.PrivateKey, digest []byte) string    { return update.Sign(key, digest) }
func SignFile(key ed25519.PrivateKey, f File, digest []byte) string {
	return update.SignFile(key, f, digest)
}
func VerifyFile(key ed25519.PublicKey, f File, digest []byte, signature string) error {
	return update.VerifyFile(key, f, digest, signature)
}
func WriteArchive(w io.Writer, dir string, entries []string, executables ...string) error {
	return update.WriteArchive(w, dir, entries, executables...)
}
