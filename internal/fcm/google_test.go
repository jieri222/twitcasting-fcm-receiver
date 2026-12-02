package fcm

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestGoogleSessionDecryptsBothEncodingsAndPersistsBeforeAck(t *testing.T) {
	path := filepath.Join(t.TempDir(), "google.json")
	t.Setenv("TC_COOKIE", "tc_id=alice; tc_ss=secret; web_devid=device")
	t.Setenv("TC_DEVICE_ID", "")
	t.Setenv("TC_CSRF_TOKEN", "csrf")
	t.Setenv("WEBHOOK_QUEUE_DIR", filepath.Join(t.TempDir(), "queue"))
	siteEntered := make(chan struct{})
	var once sync.Once
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/checkin":
			w.Write(wireFixed(wireFixed(nil, 7, 123), 8, 456))
		case "/register3":
			fmt.Fprint(w, "token=gcm-token")
		case "/projects/project/installations":
			fmt.Fprint(w, `{"fid":"fid","refreshToken":"refresh","authToken":{"token":"auth"}}`)
		case "/projects/project/registrations":
			var payload struct {
				Web map[string]string `json:"web"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Error(err)
			}
			if payload.Web["endpoint"] != "https://fcm.googleapis.com/fcm/send/gcm-token" {
				t.Error("FCM did not bind Google endpoint")
			}
			fmt.Fprint(w, `{"token":"fcm-token"}`)
		case "/push/register/fcm":
			io.Copy(io.Discard, r.Body)
			if r.Header.Get("X-CSRF-TOKEN") != "csrf" {
				t.Error("CSRF token missing")
			}
			once.Do(func() { close(siteEntered) })
			<-r.Context().Done()
		case "/webhook":
			io.Copy(io.Discard, r.Body)
			w.WriteHeader(503)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer service.Close()
	t.Setenv("WEBHOOK_URL", service.URL+"/webhook")
	local, server := net.Pipe()
	defer server.Close()
	server.SetDeadline(time.Now().Add(4 * time.Second))
	client := testGoogleClient(service)
	client.dial = func(context.Context) (net.Conn, error) { return local, nil }
	cfg := &fcmConfig{APIKey: "key", ProjectID: "project", AppID: "app"}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runGoogleSession(ctx, path, cfg, client) }()
	reader := bufio.NewReader(server)
	if _, _, err := readTestMCS(reader, true); err != nil {
		t.Fatal(err)
	}
	// Real persisted credentials are created by the mocked check-in/register3.
	stored, err := openGoogleStore(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := stored.pushState()
	if err != nil {
		t.Fatal(err)
	}
	private, _ := s.key()
	auth, _ := b64.DecodeString(s.Auth)
	_, sender, _ := testPushKeys(t)
	if err = sendTestMCS(server, 3, []byte{0x0a, 0x00}, true); err != nil {
		t.Fatal(err)
	}
	select {
	case <-siteEntered:
	case <-ctx.Done():
		t.Fatal("site registration did not start")
	}
	variants := []string{"aes128gcm", "aesgcm", "aesgcm-padded-salt", "aesgcm-padded-headers", "aes128gcm-after-queued-notifications"}
	for _, variant := range variants {
		encoding := "aesgcm"
		if strings.HasPrefix(variant, "aes128gcm") {
			encoding = "aes128gcm"
		}
		var encrypted []byte
		headers := map[string]string{"content-encoding": encoding, "subtype": stored.record.Subtype}
		if encoding == "aes128gcm" {
			encrypted = encryptAES128GCMForTest(t, []byte("payload"), private, sender, auth, 4096)
		} else {
			var legacy map[string]string
			encrypted, legacy = encryptLegacyAESGCMForTest(t, []byte("payload"), private, sender, auth)
			headers["crypto-key"] = legacy["crypto_key"]
			headers["encryption"] = legacy["encryption"]
			if variant == "aesgcm-padded-salt" || variant == "aesgcm-padded-headers" {
				salt, err := b64.DecodeString(strings.TrimPrefix(legacy["encryption"], "salt="))
				if err != nil {
					t.Fatal(err)
				}
				headers["encryption"] = "salt=" + base64.URLEncoding.EncodeToString(salt)
			}
			if variant == "aesgcm-padded-headers" {
				senderKey, err := b64.DecodeString(strings.TrimPrefix(legacy["crypto_key"], "dh="))
				if err != nil {
					t.Fatal(err)
				}
				headers["crypto-key"] = "dh=" + base64.URLEncoding.EncodeToString(senderKey)
			}
		}
		body := wireBytes(wireString(nil, 9, variant), 21, encrypted)
		for key, value := range headers {
			body = wireBytes(body, 7, wireString(wireString(nil, 1, key), 2, value))
		}
		if err = sendTestMCS(server, 8, body, false); err != nil {
			t.Fatal(err)
		}
		tag, _, err := readTestMCS(reader, false)
		if err != nil || tag != 7 {
			t.Fatalf("ACK tag %d, error %v", tag, err)
		}
	}
	files, err := filepath.Glob(filepath.Join(os.Getenv("WEBHOOK_QUEUE_DIR"), "*.json"))
	if err != nil || len(files) != len(variants) {
		t.Fatalf("missing durable payloads before ACK: %v", err)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("workers did not stop")
	}
	stored, err = openGoogleStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored.record.PersistentIDs) != len(variants) {
		t.Fatal("message IDs were not persisted")
	}
	s, err = stored.pushState()
	if err != nil {
		t.Fatal(err)
	}
	if s.FCMToken != "fcm-token" || s.SiteToken != "" {
		t.Fatal("FCM state lost or blocked site marked registered")
	}
}
