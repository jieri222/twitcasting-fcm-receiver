package fcm

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestLoadStateCreatesAndReloadsState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	t.Setenv("STATE_FILE", path)

	created, err := LoadState()
	if err != nil {
		t.Fatalf("LoadState() creating state: %v", err)
	}
	if created.ChannelID == "" {
		t.Fatal("created state has empty ChannelID")
	}
	if _, err := created.key(); err != nil {
		t.Fatalf("created state has invalid private key: %v", err)
	}
	if auth, err := b64.DecodeString(created.Auth); err != nil || len(auth) != 16 {
		t.Fatalf("created state Auth decoded length = %d, error = %v; want 16 bytes", len(auth), err)
	}

	created.UAID = "uaid-123"
	created.Endpoint = "https://push.example/endpoint"
	created.FCMToken = "fcm-token"
	if err := created.save(); err != nil {
		t.Fatalf("save state: %v", err)
	}

	reloaded, err := LoadState()
	if err != nil {
		t.Fatalf("LoadState() reloading state: %v", err)
	}
	if reloaded.ChannelID != created.ChannelID || reloaded.UAID != created.UAID || reloaded.Endpoint != created.Endpoint || reloaded.FCMToken != created.FCMToken {
		t.Fatalf("reloaded state = %#v, want saved state %#v", reloaded, created)
	}
}

func TestLoadStateRejectsInvalidJSON(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatalf("write invalid state: %v", err)
	}
	t.Setenv("STATE_FILE", path)

	if _, err := LoadState(); err == nil {
		t.Fatal("LoadState() error = nil, want invalid JSON error")
	}
}

func TestStateSaveUsesRestrictedFileMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not expose Unix file permission bits consistently")
	}

	path := filepath.Join(t.TempDir(), "state.json")
	t.Setenv("STATE_FILE", path)
	state := &State{ChannelID: "channel"}
	if err := state.save(); err != nil {
		t.Fatalf("save state: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat state file: %v", err)
	}
	if got, want := info.Mode().Perm(), os.FileMode(0o600); got != want {
		t.Fatalf("state file mode = %04o, want %04o", got, want)
	}

	var decoded State
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read saved state: %v", err)
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("saved state is invalid JSON: %v", err)
	}
}

func TestLoadStateRejectsCorruptCredentials(t *testing.T) {
	for _, kind := range []string{"private key", "auth encoding", "auth length", "channel", "installation", "endpoint", "token"} {
		t.Run(kind, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "state.json")
			t.Setenv("STATE_FILE", path)
			s, err := LoadState()
			if err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "private key":
				s.Priv = "invalid"
			case "auth encoding":
				s.Auth = "!"
			case "auth length":
				s.Auth = b64.EncodeToString([]byte("short"))
			case "channel":
				s.ChannelID = "invalid"
			case "installation":
				s.FID = "fid"
			case "endpoint":
				s.Endpoint = "http://example.com"
				s.UAID = "uaid"
			case "token":
				s.FCMToken = "token"
			}
			if err := s.save(); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadState(); err == nil {
				t.Fatal("corrupt credentials accepted")
			}
		})
	}
}
