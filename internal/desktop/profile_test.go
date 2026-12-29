package desktop

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/ddy314/gomeet/internal/relay"
)

func TestExternalProfile(t *testing.T) {
	id, err := relay.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "client.json")
	t.Setenv("GOMEET_PROFILE", file)
	if loadProfile() != (relay.Endpoint{}) {
		t.Fatal("missing profile has a default endpoint")
	}
	want := id.Client("127.0.0.1:47891")
	data, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	if loadProfile() != want {
		t.Fatal("failed to read external profile")
	}
	private, err := json.Marshal(id)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][]byte{private, append(data, '{', '}'), []byte(`{"Address":"127.0.0.1:47891"}`)} {
		if err := os.WriteFile(file, bad, 0600); err != nil {
			t.Fatal(err)
		}
		if loadProfile() != (relay.Endpoint{}) {
			t.Fatal("accepted invalid or private server profile")
		}
	}
}
