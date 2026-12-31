package desktop

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ddy314/gomeet/internal/meeting"
	"github.com/ddy314/gomeet/internal/relaytest"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// This exercises the real per-user protocol association. Only run it on
// disposable Windows runners, never change a developer's default handler.
func TestWindowsInvitationHandler(t *testing.T) {
	bundle := os.Getenv("GOMEET_TEST_WINDOWS_BUNDLE")
	if bundle == "" {
		t.Skip("requires an installed client on a disposable Windows runner")
	}
	if os.Getenv("RUNNER_ENVIRONMENT") != "github-hosted" {
		t.Fatal("protocol registration tests require an ephemeral hosted runner")
	}
	dir := t.TempDir()
	t.Setenv("APPDATA", dir)
	t.Setenv("GOMEET_PROFILE", "")
	if err := os.Mkdir(filepath.Join(dir, "GoMeet"), 0700); err != nil {
		t.Fatal(err)
	}
	prefs := []byte(`{"name":"LinkGuest","general":{"startUnmuted":true}}`)
	if err := os.WriteFile(filepath.Join(dir, "GoMeet", "settings.json"), prefs, 0600); err != nil {
		t.Fatal(err)
	}
	endpoint := relaytest.Start(t)
	profile, err := json.Marshal(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	// Launch from a directory with spaces, just as a user might unzip it.
	folder := filepath.Join(dir, "GoMeet desktop")
	if err := os.CopyFS(folder, os.DirFS(bundle)); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(folder, "GoMeet.exe")
	if err := os.WriteFile(filepath.Join(folder, "client.json"), profile, 0600); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"existing", "cold"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
			defer cancel()
			events := make(chan meeting.State, 16)
			done := make(chan error, 1)
			go func() {
				done <- meeting.New().Run(ctx, meeting.Config{Name: "Host", Server: endpoint, Create: true, Audio: meeting.Audio{Disabled: true}}, func(s meeting.State) {
					select {
					case events <- s:
					case <-ctx.Done():
					}
				})
			}()
			next := func() meeting.State {
				select {
				case s := <-events:
					return s
				case err := <-done:
					t.Fatalf("host exited: %v", err)
				case <-ctx.Done():
					t.Fatal("timed out waiting for desktop guest")
				}
				return meeting.State{}
			}
			link := "gomeet://join/" + next().Invite.Code
			var args []string
			if mode == "cold" {
				args = append(args, link)
			}
			client := exec.CommandContext(ctx, exe, args...)
			client.Stderr = os.Stderr
			if err := client.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = client.Process.Kill(); _ = client.Wait() }()
			if mode == "existing" {
				// Windows resolves the URL through the handler the first
				// process registered. Verify the entire quoted command.
				for {
					k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Classes\gomeet\shell\open\command`, registry.QUERY_VALUE)
					if err == nil {
						got, _, err := k.GetStringValue("")
						k.Close()
						if err == nil && strings.EqualFold(got, `"`+exe+`" "%1"`) {
							break
						}
					}
					if ctx.Err() != nil {
						t.Fatal("Windows protocol command missing or incorrectly quoted")
					}
					time.Sleep(100 * time.Millisecond)
				}
				uri, err := windows.UTF16PtrFromString(link)
				if err != nil {
					t.Fatal(err)
				}
				if err := windows.ShellExecute(0, nil, uri, nil, nil, windows.SW_SHOWNORMAL); err != nil {
					t.Fatal(err)
				}
			}
			for {
				s := next()
				if len(s.Others) > 1 {
					t.Fatal("more than one client joined")
				}
				if len(s.Others) == 1 && s.Others[0].Status == meeting.Connected {
					if !s.Others[0].Muted || s.Others[0].Name != "LinkGuest" {
						t.Fatal("link failed to keep the nickname or opened a live microphone")
					}
					t.Log("Windows guest joined the local host muted")
					return
				}
			}
		})
	}
}
