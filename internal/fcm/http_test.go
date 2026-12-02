package fcm

import (
	"context"
	"crypto/ecdh"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"twitcasting-fcm-receiver/internal/client"
)

func TestRegisterFCMHTTPFlow(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.json")
	t.Setenv("STATE_FILE", statePath)

	privateBytes := make([]byte, 32)
	privateBytes[len(privateBytes)-1] = 1
	privateKey, err := ecdh.P256().NewPrivateKey(privateBytes)
	if err != nil {
		t.Fatalf("create test private key: %v", err)
	}
	p256dh := privateKey.PublicKey().Bytes()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("request method = %q, want POST", r.Method)
		}
		if got := r.Header.Get("x-goog-api-key"); got != "test-api-key" {
			t.Errorf("x-goog-api-key = %q, want test-api-key", got)
		}
		if got := r.Header.Get("Content-Type"); got != "application/json" {
			t.Errorf("Content-Type = %q, want application/json", got)
		}

		switch r.URL.Path {
		case "/projects/test-project/installations":
			var payload struct {
				FID         string `json:"fid"`
				AuthVersion string `json:"authVersion"`
				AppID       string `json:"appId"`
				SDKVersion  string `json:"sdkVersion"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Errorf("decode installation request: %v", err)
			} else {
				fidBytes, decodeErr := base64.RawURLEncoding.DecodeString(payload.FID)
				if decodeErr != nil || len(payload.FID) != 22 || len(fidBytes) != 16 || fidBytes[0]&0xf0 != 0x70 {
					t.Errorf("generated FID %q does not have the expected Firebase FID encoding", payload.FID)
				}
				if payload.AuthVersion != "FIS_v2" || payload.AppID != "test-app" || payload.SDKVersion != sdkVersion {
					t.Errorf("installation payload = %#v, incorrect authVersion/appId/sdkVersion", payload)
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"fid":"server-fid","refreshToken":"refresh-secret","authToken":{"token":"installation-auth"}}`)

		case "/projects/test-project/registrations":
			if got, want := r.Header.Get("x-goog-firebase-installations-auth"), "FIS installation-auth"; got != want {
				t.Errorf("installations auth header = %q, want %q", got, want)
			}
			var payload struct {
				Web map[string]string `json:"web"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Errorf("decode FCM registration request: %v", err)
			} else {
				if payload.Web["endpoint"] != "https://push.example/channel" || payload.Web["auth"] == "" {
					t.Errorf("web endpoint/auth fields = %#v", payload.Web)
				}
				if payload.Web["p256dh"] != b64.EncodeToString(p256dh) {
					t.Errorf("web p256dh = %q, want encoded receiver public key", payload.Web["p256dh"])
				}
				if payload.Web["applicationPubKey"] != "test-vapid-public-key" {
					t.Errorf("applicationPubKey = %q, want configured VAPID key", payload.Web["applicationPubKey"])
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"token":"fcm-token-from-server"}`)

		default:
			t.Errorf("unexpected request path: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	state, err := LoadState()
	if err != nil {
		t.Fatal(err)
	}
	state.UAID = "test-uaid"
	state.Endpoint = "https://push.example/channel"
	fc := FCMClient{
		Client:               &client.Client{HTTPClient: server.Client(), DefaultHeaders: make(http.Header)},
		installationsBaseURL: server.URL,
		registrationsBaseURL: server.URL,
	}
	config := &fcmConfig{
		APIKey:    "test-api-key",
		ProjectID: "test-project",
		AppID:     "test-app",
		VAPIDKey:  "test-vapid-public-key",
	}
	if err := fc.registerFCM(context.Background(), config, state, p256dh); err != nil {
		t.Fatalf("registerFCM() error = %v", err)
	}
	if state.FID != "server-fid" || state.RefreshToken != "refresh-secret" || state.FCMToken != "fcm-token-from-server" {
		t.Fatalf("updated state = %#v, unexpected installation or registration values", state)
	}

	reloaded, err := LoadState()
	if err != nil {
		t.Fatalf("reload state after FCM registration: %v", err)
	}
	if reloaded.FCMToken != state.FCMToken || reloaded.RefreshToken != state.RefreshToken {
		t.Fatalf("persisted state = %#v, want FCM token and refresh token", reloaded)
	}
}

func TestInstallAuthTokenRefreshHTTPFlow(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got, want := r.URL.Path, "/projects/test-project/installations/existing-fid/authTokens:generate"; got != want {
			t.Errorf("request path = %q, want %q", got, want)
		}
		if got, want := r.Header.Get("Authorization"), "FIS existing-refresh-token"; got != want {
			t.Errorf("Authorization = %q, want %q", got, want)
		}
		if got := r.Header.Get("x-goog-api-key"); got != "test-api-key" {
			t.Errorf("x-goog-api-key = %q, want test-api-key", got)
		}
		var payload struct {
			Installation struct {
				AppID      string `json:"appId"`
				SDKVersion string `json:"sdkVersion"`
			} `json:"installation"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode refresh request: %v", err)
		} else if payload.Installation.AppID != "test-app" || payload.Installation.SDKVersion != sdkVersion {
			t.Errorf("installation payload = %#v, unexpected values", payload.Installation)
		}
		_, _ = fmt.Fprint(w, `{"token":"refreshed-auth-token"}`)
	}))
	defer server.Close()

	fc := FCMClient{
		Client:               &client.Client{HTTPClient: server.Client(), DefaultHeaders: make(http.Header)},
		installationsBaseURL: server.URL,
	}
	config := &fcmConfig{APIKey: "test-api-key", ProjectID: "test-project", AppID: "test-app"}
	state := &State{FID: "existing-fid", RefreshToken: "existing-refresh-token"}

	token, err := fc.installAuthToken(context.Background(), config, state)
	if err != nil {
		t.Fatalf("installAuthToken() error = %v", err)
	}
	if token != "refreshed-auth-token" {
		t.Fatalf("installAuthToken() = %q, want refreshed-auth-token", token)
	}
}

func TestEnsureSiteHTTPFlow(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.json")
	t.Setenv("STATE_FILE", statePath)
	t.Setenv("TC_COOKIE", "tc_id=user-123; tc_ss=session-456; web_devid=device-789")
	t.Setenv("TC_DEVICE_ID", "")
	t.Setenv("TC_CSRF_TOKEN", "")

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/notifyindex.php" {
			if r.Header.Get("Cookie") != "tc_id=user-123; tc_ss=session-456; web_devid=device-789" {
				t.Error("missing session cookie")
			}
			fmt.Fprint(w, `<meta name="tc-page-variables" content="{&quot;csrf_token&quot;:&quot;test-csrf-token&quot;}">`)
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/push/register/fcm" {
			t.Errorf("request = %s %s, want POST /push/register/fcm", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Cookie"); got != "tc_id=user-123; tc_ss=session-456; web_devid=device-789" {
			t.Errorf("Cookie header = %q", got)
		}
		if got := r.Header.Get("Origin"); got != "https://twitcasting.tv" {
			t.Errorf("Origin = %q, want TwitCasting origin", got)
		}
		if got := r.Header.Get("X-CSRF-TOKEN"); got != "test-csrf-token" {
			t.Errorf("X-CSRF-TOKEN = %q, want test-csrf-token", got)
		}
		var payload map[string]string
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode site registration request: %v", err)
		} else if payload["device_id"] != "device-789" || payload["token"] != "fcm-token" {
			t.Errorf("site registration payload = %#v", payload)
		}
		_, _ = fmt.Fprint(w, "{}")
	}))
	defer server.Close()

	fc := FCMClient{
		Client:      &client.Client{HTTPClient: server.Client(), DefaultHeaders: make(http.Header)},
		siteBaseURL: server.URL,
		webBaseURL:  server.URL,
	}
	state := &State{FCMToken: "fcm-token"}
	if err := fc.ensureSite(context.Background(), state); err != nil {
		t.Fatalf("ensureSite() error = %v", err)
	}
	if state.SiteToken != state.FCMToken {
		t.Fatalf("SiteToken = %q, want FCM token %q", state.SiteToken, state.FCMToken)
	}
}

func TestDoJSONReturnsHTTPAndJSONErrors(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		body    string
		wantErr string
	}{
		{name: "server error", status: http.StatusBadGateway, body: "bad gateway", wantErr: "502"},
		{name: "invalid success JSON", status: http.StatusOK, body: "not-json", wantErr: "invalid character"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = fmt.Fprint(w, tt.body)
			}))
			defer server.Close()

			fc := FCMClient{Client: &client.Client{HTTPClient: server.Client(), DefaultHeaders: make(http.Header)}}
			var response struct {
				Token string `json:"token"`
			}
			err := fc.doJSON(context.Background(), server.URL, make(http.Header), nil, &response)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("doJSON() error = %v, want to contain %q", err, tt.wantErr)
			}
		})
	}
}
