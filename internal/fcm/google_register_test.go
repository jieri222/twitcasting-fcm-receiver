package fcm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"
	"twitcasting-fcm-receiver/internal/client"
)

func testGoogleClient(server *httptest.Server) googleClient {
	return googleClient{fcm: FCMClient{Client: &client.Client{HTTPClient: server.Client()}, installationsBaseURL: server.URL, registrationsBaseURL: server.URL, siteBaseURL: server.URL, webBaseURL: server.URL}, checkinURL: server.URL + "/checkin", registerURL: server.URL + "/register3"}
}

func TestGooglePreparePersistsAndReusesDevice(t *testing.T) {
	path := filepath.Join(t.TempDir(), "google.json")
	cfg := &fcmConfig{APIKey: "key", ProjectID: "project", AppID: "app"}
	const security = uint64(1<<63) + 19
	registrations := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/checkin":
			if r.Header.Get("Content-Type") != "application/x-protobuf" {
				t.Error("wrong check-in content type")
			}
			w.Write(wireFixed(wireFixed(nil, 7, 123), 8, security))
		case "/register3":
			registrations++
			if err := r.ParseForm(); err != nil {
				t.Error(err)
			}
			if r.Header.Get("Authorization") != "AidLogin 123:9223372036854775827" {
				t.Error("unsigned device token corrupted")
			}
			if r.Form.Get("sender") != googleServerKey || r.Form.Get("app") != "org.chromium.linux" || r.Form.Get("X-subtype") == "" {
				t.Error("incorrect GCM registration")
			}
			fmt.Fprint(w, "token=gcm-token")
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	c := testGoogleClient(server)
	store, err := openGoogleStore(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.prepare(context.Background(), store, cfg)
	if err != nil {
		t.Fatal(err)
	}
	private := s.Priv
	if s.Endpoint != "https://fcm.googleapis.com/fcm/send/gcm-token" {
		t.Fatal("wrong endpoint")
	}
	if err = store.remember("pid"); err != nil {
		t.Fatal(err)
	}
	// Saving worker state must merge with, rather than replace, persistent IDs.
	s.FCMToken = "fcm-token"
	if err = s.save(); err != nil {
		t.Fatal(err)
	}
	store, err = openGoogleStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(store.record.PersistentIDs) != 1 {
		t.Fatal("registration save discarded pending ID")
	}
	s, err = c.prepare(context.Background(), store, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if registrations != 1 || s.Priv != private || s.FCMToken != "fcm-token" {
		t.Fatal("restart replaced existing device or keys")
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal("state permissions")
	}
}

func TestGoogleRejectsInvalidCheckinAndRegistration(t *testing.T) {
	for _, mode := range []string{"missing device", "malformed protobuf", "HTTP failure", "error body", "empty token"} {
		t.Run(mode, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/checkin" {
					switch mode {
					case "missing device":
						w.Write([]byte{0x08, 0x01})
					case "malformed protobuf":
						w.Write([]byte{0xff})
					case "HTTP failure":
						w.WriteHeader(503)
					default:
						w.Write(wireFixed(wireFixed(nil, 7, 123), 8, 456))
					}
					return
				}
				if mode == "error body" {
					fmt.Fprint(w, "Error=AUTHENTICATION_FAILED")
				} else {
					fmt.Fprint(w, "token=")
				}
			}))
			defer server.Close()
			path := filepath.Join(t.TempDir(), "google.json")
			store, _ := openGoogleStore(path)
			if _, err := testGoogleClient(server).prepare(context.Background(), store, &fcmConfig{APIKey: "key", ProjectID: "project", AppID: "app"}); err == nil {
				t.Fatal("invalid response accepted")
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatal("failed registration wrote credentials")
			}
		})
	}
}

func TestGoogleStateIsSeparateAndValidated(t *testing.T) {
	t.Setenv("STATE_FILE", filepath.Join(t.TempDir(), "state.json"))
	t.Setenv("GOOGLE_STATE_FILE", "")
	t.Setenv("FCM_API_KEY", "key")
	t.Setenv("FCM_PROJECT_ID", "project")
	t.Setenv("FCM_APP_ID", "app")
	receiver, err := NewGoogleReceiver()
	if err != nil {
		t.Fatal(err)
	}
	if receiver.path != statePath()+".google.json" {
		t.Fatal("Google state not isolated")
	}
	t.Setenv("GOOGLE_STATE_FILE", statePath())
	if _, err = NewGoogleReceiver(); err == nil {
		t.Fatal("Mozilla state path accepted")
	}
	t.Setenv("GOOGLE_STATE_FILE", "")
	t.Setenv("FCM_API_KEY", "")
	if _, err = NewGoogleReceiver(); err == nil {
		t.Fatal("missing config accepted")
	}
	path := filepath.Join(t.TempDir(), "google.json")
	for _, body := range []string{"{", `{}`, `{"version":1,"config_hash":"hash","android_id":1,"security_token":2,"gcm_token":"token","subtype":"type","push":{}}`} {
		if err = os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err = openGoogleStore(path); err == nil {
			t.Fatal("invalid state accepted")
		}
	}
}

func TestCheckinUsesFixed64SecurityToken(t *testing.T) {
	fields, err := wireFields(checkinRequest(123, 456))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, f := range fields {
		if f.number == 13 {
			found = f.kind == protowire.Fixed64Type && f.value == 456
		}
	}
	if !found {
		t.Fatal("check-in security token must use fixed64")
	}
}

func TestGoogleRecoveryPreservesCredentialsOnTransientFailure(t *testing.T) {
	for _, mode := range []string{"temporary failure", "revoked checkin", "configuration changed", "login rejected"} {
		t.Run(mode, func(t *testing.T) {
			cfg := &fcmConfig{APIKey: "key", ProjectID: "project", AppID: "app"}
			phase := 0
			registrations := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/register3" {
					registrations++
					fmt.Fprint(w, "token=token")
					return
				}
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				fields, err := wireFields(raw)
				if err != nil {
					t.Error(err)
				}
				hasID := false
				for _, f := range fields {
					if f.number == 2 && f.value != 0 {
						hasID = true
					}
				}
				if phase == 1 && mode == "temporary failure" {
					w.WriteHeader(503)
					return
				}
				if phase == 1 && mode == "revoked checkin" && hasID {
					w.WriteHeader(401)
					return
				}
				w.Write(wireFixed(wireFixed(nil, 7, 123), 8, 456))
			}))
			defer server.Close()
			c := testGoogleClient(server)
			path := filepath.Join(t.TempDir(), "google.json")
			store, _ := openGoogleStore(path)
			s, err := c.prepare(context.Background(), store, cfg)
			if err != nil {
				t.Fatal(err)
			}
			private := s.Priv
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			phase = 1
			if mode == "configuration changed" {
				cfg = &fcmConfig{APIKey: "new-key", ProjectID: "project", AppID: "app"}
			}
			if mode == "login rejected" {
				if err = store.update(func(r *googleRecord) { r.ResetDevice = true }); err != nil {
					t.Fatal(err)
				}
			}
			s, err = c.prepare(context.Background(), store, cfg)
			if mode == "temporary failure" {
				if err == nil {
					t.Fatal("expected temporary failure")
				}
				after, readErr := os.ReadFile(path)
				if readErr != nil || string(before) != string(after) {
					t.Fatal("temporary failure replaced credentials")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if registrations != 2 || s.Priv == private || store.record.ResetDevice {
				t.Fatal("device was not regenerated after invalidation")
			}
		})
	}
}

func TestGooglePersistentHistoryIsBounded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "google.json")
	identity := googleRecord{Version: googleStateVersion, ConfigHash: "hash", AndroidID: 1, SecurityToken: 2, GCMToken: "token", Subtype: "subtype"}
	s, err := newGooglePush(identity)
	if err != nil {
		t.Fatal(err)
	}
	identity.Push, err = json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	store := &googleStore{path: path, record: identity}
	for i := 0; i < 260; i++ {
		if err = store.remember(fmt.Sprint(i)); err != nil {
			t.Fatal(err)
		}
	}
	loaded, err := openGoogleStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.record.PersistentIDs) != 256 || loaded.record.PersistentIDs[0] != "4" {
		t.Fatal("unbounded persistent ID history")
	}
}
