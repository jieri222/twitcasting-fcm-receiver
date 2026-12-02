package fcm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"twitcasting-fcm-receiver/internal/client"
)

func testState(t *testing.T) *State {
	t.Helper()
	t.Setenv("STATE_FILE", filepath.Join(t.TempDir(), "state.json"))
	s, err := LoadState()
	if err != nil {
		t.Fatal(err)
	}
	s.UAID, s.Endpoint = "uaid", "https://push.example/channel"
	return s
}

func testFCMConfig(t *testing.T) *fcmConfig {
	t.Helper()
	t.Setenv("FCM_API_KEY", "key")
	t.Setenv("FCM_PROJECT_ID", "project")
	t.Setenv("FCM_APP_ID", "app")
	t.Setenv("FCM_VAPID_KEY", "")
	t.Setenv("TC_COOKIE", "")
	return fcmConfigFromEnv()
}

func TestEnsureFCMRefreshAndRecovery(t *testing.T) {
	for _, mode := range []string{"fresh", "stale", "legacy", "changed config", "missing registration", "revoked installation", "server failure"} {
		t.Run(mode, func(t *testing.T) {
			s := testState(t)
			cfg := testFCMConfig(t)
			priv, _ := s.key()
			s.FCMToken, s.FID, s.RefreshToken = "old-token", "fid", "refresh"
			s.InstallationConfigHash = fingerprint(cfg.APIKey, cfg.ProjectID, cfg.AppID)
			s.FCMConfigHash = registrationHash(cfg, s, priv.PublicKey().Bytes())
			s.FCMUpdatedAt = time.Now()
			if mode != "fresh" {
				s.FCMUpdatedAt = time.Now().Add(-8 * 24 * time.Hour)
			}
			if mode == "legacy" {
				s.FCMConfigHash = ""
				s.FCMUpdatedAt = time.Time{}
			}
			if mode == "changed config" {
				t.Setenv("FCM_VAPID_KEY", "changed")
			}
			var methods []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "authTokens:generate"):
					if mode == "revoked installation" {
						w.WriteHeader(401)
						return
					}
					fmt.Fprint(w, `{"token":"auth"}`)
				case strings.HasSuffix(r.URL.Path, "/installations"):
					fmt.Fprint(w, `{"fid":"new-fid","refreshToken":"new-refresh","authToken":{"token":"auth"}}`)
				case strings.Contains(r.URL.Path, "/registrations"):
					methods = append(methods, r.Method)
					if mode == "server failure" {
						w.WriteHeader(503)
						return
					}
					if mode == "missing registration" && r.Method == http.MethodPatch {
						w.WriteHeader(404)
						return
					}
					fmt.Fprint(w, `{"token":"new-token"}`)
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
					w.WriteHeader(404)
				}
			}))
			defer server.Close()
			fc := FCMClient{Client: &client.Client{HTTPClient: server.Client()}, installationsBaseURL: server.URL, registrationsBaseURL: server.URL}
			err := fc.ensureFCM(context.Background(), s, priv)
			if mode == "server failure" {
				if err == nil || s.FCMToken != "old-token" || time.Since(s.FCMUpdatedAt) < registrationMaxAge {
					t.Fatalf("failed refresh lost existing registration: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if mode == "fresh" {
				if len(methods) != 0 || s.FCMToken != "old-token" {
					t.Fatal("fresh registration was replaced")
				}
				return
			}
			want := "PATCH"
			if mode == "legacy" || mode == "changed config" || mode == "revoked installation" {
				want = "POST"
			}
			if len(methods) == 0 || methods[0] != want {
				t.Fatalf("methods = %v, want first %s", methods, want)
			}
			if mode == "missing registration" && strings.Join(methods, ",") != "PATCH,POST" {
				t.Fatalf("missing fallback: %v", methods)
			}
			if s.FCMToken != "new-token" || time.Since(s.FCMUpdatedAt) > time.Minute {
				t.Fatal("registration metadata not updated")
			}
			loaded, err := LoadState()
			if err != nil {
				t.Fatal(err)
			}
			if loaded.FCMToken != "new-token" || loaded.FCMConfigHash != s.FCMConfigHash {
				t.Fatal("registration not persisted")
			}
		})
	}
}

func TestEnsureSiteTracksAccountAndDeviceWithoutFCMConfig(t *testing.T) {
	t.Setenv("TC_CSRF_TOKEN", "test-csrf-token")
	s := testState(t)
	s.FCMToken = "token"
	t.Setenv("FCM_API_KEY", "")
	t.Setenv("TC_DEVICE_ID", "")
	count := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count++
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if body["token"] != "token" || body["device_id"] == "" {
			t.Error("invalid registration")
		}
		fmt.Fprint(w, `{}`)
	}))
	defer server.Close()
	fc := FCMClient{Client: &client.Client{HTTPClient: server.Client()}, siteBaseURL: server.URL}
	priv, _ := s.key()
	for i, cookie := range []string{
		"tc_id=alice; tc_ss=secret; web_devid=device1",
		"tc_id=alice; tc_ss=newsecret; web_devid=device1",
		"tc_id=bob; tc_ss=secret; web_devid=device1",
		"tc_id=bob; tc_ss=secret; web_devid=device2",
	} {
		t.Setenv("TC_COOKIE", cookie)
		if err := fc.ensureFCM(context.Background(), s, priv); err != nil {
			t.Fatal(err)
		}
		want := []int{1, 1, 2, 3}[i]
		if count != want {
			t.Fatalf("requests = %d, want %d", count, want)
		}
	}
}

func TestEnsureSiteRetriesAfterStateSaveFailure(t *testing.T) {
	t.Setenv("TC_CSRF_TOKEN", "test-csrf-token")
	s := testState(t)
	s.FCMToken = "token"
	t.Setenv("TC_COOKIE", "tc_id=alice; tc_ss=secret; web_devid=device")
	t.Setenv("TC_DEVICE_ID", "")
	count := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { count++; fmt.Fprint(w, `{}`) }))
	defer server.Close()
	fc := FCMClient{Client: &client.Client{HTTPClient: server.Client()}, siteBaseURL: server.URL}
	t.Setenv("STATE_FILE", filepath.Join(t.TempDir(), "missing", "state.json"))
	if err := fc.ensureSite(context.Background(), s); err == nil {
		t.Fatal("wanted persistence error")
	}
	t.Setenv("STATE_FILE", filepath.Join(t.TempDir(), "state.json"))
	if err := fc.ensureSite(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatal("failed save suppressed retry")
	}
}

func TestEnsureSiteRejectsUnexpectedSuccessResponse(t *testing.T) {
	t.Setenv("TC_CSRF_TOKEN", "test-csrf-token")
	for _, body := range []string{"<html>login</html>", "null", `{"error":"unauthorized"}`} {
		t.Run(body, func(t *testing.T) {
			s := testState(t)
			s.FCMToken = "token"
			t.Setenv("TC_COOKIE", "tc_id=alice; tc_ss=secret; web_devid=device")
			t.Setenv("TC_DEVICE_ID", "")
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body) }))
			defer server.Close()
			fc := FCMClient{Client: &client.Client{HTTPClient: server.Client()}, siteBaseURL: server.URL}
			if err := fc.ensureSite(context.Background(), s); err == nil {
				t.Fatal("unexpected response accepted")
			}
			if s.SiteToken != "" {
				t.Fatal("unconfirmed binding was cached")
			}
		})
	}
}
