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
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"twitcasting-fcm-receiver/internal/client"
)

func readPush(ctx context.Context, c *websocket.Conn) (msg, error) {
	_, raw, err := c.Read(ctx)
	var m msg
	if err == nil {
		err = json.Unmarshal(raw, &m)
	}
	return m, err
}

func TestSessionReceivesWhileSiteRegistrationBlocked(t *testing.T) {
	t.Setenv("TC_CSRF_TOKEN", "test-csrf-token")
	s := testState(t)
	s.FCMToken = "saved-token"
	t.Setenv("FCM_API_KEY", "")
	t.Setenv("TC_COOKIE", "tc_id=alice; tc_ss=secret; web_devid=device")
	t.Setenv("TC_DEVICE_ID", "")
	t.Setenv("WEBHOOK_QUEUE_DIR", t.TempDir())
	webhook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	defer webhook.Close()
	t.Setenv("WEBHOOK_URL", webhook.URL)
	siteEntered := make(chan struct{})
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		close(siteEntered)
		<-r.Context().Done()
	}))
	defer site.Close()
	fc := FCMClient{Client: &client.Client{HTTPClient: site.Client()}, siteBaseURL: site.URL}
	priv, _ := s.key()
	auth, _ := b64.DecodeString(s.Auth)
	_, sender, _ := testPushKeys(t)
	body := encryptAES128GCMForTest(t, []byte("payload"), priv, sender, auth, 4096)
	uaid, channel := s.UAID, s.ChannelID
	serverResult := make(chan error, 1)
	push := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			serverResult <- err
			return
		}
		defer c.CloseNow()
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		hello, err := readPush(ctx, c)
		if err != nil {
			serverResult <- err
			return
		}
		if hello.UAID != uaid || len(hello.ChannelIDs) != 1 {
			serverResult <- fmt.Errorf("existing state not resumed")
			return
		}
		if err := sendWebSocketMessage(ctx, c, msg{MessageType: "hello", Status: 200, UAID: uaid}); err != nil {
			serverResult <- err
			return
		}
		select {
		case <-siteEntered:
		case <-ctx.Done():
			serverResult <- ctx.Err()
			return
		}
		for i := 0; i < 2; i++ {
			if err := sendWebSocketMessage(ctx, c, msg{MessageType: "notification", ChannelID: channel, Version: "version", Data: b64.EncodeToString(body)}); err != nil {
				serverResult <- err
				return
			}
			ack, err := readPush(ctx, c)
			if err != nil {
				serverResult <- err
				return
			}
			if ack.MessageType != "ack" || len(ack.Updates) != 1 || ack.Updates[0].Version != "version" {
				serverResult <- fmt.Errorf("bad ack")
				return
			}
		}
		files, err := filepath.Glob(filepath.Join(os.Getenv("WEBHOOK_QUEUE_DIR"), "*.json"))
		if err != nil || len(files) != 1 {
			serverResult <- fmt.Errorf("ack without durable deduplicated entry: %v", err)
			return
		}
		serverResult <- nil
	}))
	defer push.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sessionDone := make(chan error, 1)
	go func() {
		sessionDone <- runSession(ctx, s, "ws"+strings.TrimPrefix(push.URL, "http"), nil, fc, time.Minute)
	}()
	select {
	case err := <-serverResult:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	cancel()
	select {
	case <-sessionDone:
	case <-time.After(time.Second):
		t.Fatal("session workers did not terminate")
	}
}

func TestSessionInitialRegistrationAndUAIDReset(t *testing.T) {
	for _, reset := range []bool{false, true} {
		t.Run(fmt.Sprint(reset), func(t *testing.T) {
			s := testState(t)
			if reset {
				s.FCMToken = "old-token"
			} else {
				s.UAID = ""
				s.Endpoint = ""
			}
			t.Setenv("FCM_API_KEY", "")
			t.Setenv("TC_COOKIE", "")
			t.Setenv("WEBHOOK_URL", "")
			channel := s.ChannelID
			ready := make(chan struct{}, 1)
			result := make(chan error, 1)
			push := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
				if err != nil {
					result <- err
					return
				}
				defer c.CloseNow()
				ctx, cancel := context.WithTimeout(r.Context(), time.Second)
				defer cancel()
				if _, err = readPush(ctx, c); err != nil {
					result <- err
					return
				}
				if err = sendWebSocketMessage(ctx, c, msg{MessageType: "hello", Status: 200, UAID: "new-uaid"}); err != nil {
					result <- err
					return
				}
				registration, err := readPush(ctx, c)
				if err != nil {
					result <- err
					return
				}
				if registration.MessageType != "register" || registration.ChannelID != channel {
					result <- fmt.Errorf("missing channel registration")
					return
				}
				select {
				case <-ready:
					result <- fmt.Errorf("ready before endpoint registration")
					return
				default:
				}
				if err = sendWebSocketMessage(ctx, c, msg{MessageType: "register", Status: 200, ChannelID: channel, PushEndpoint: "https://push.example/new"}); err != nil {
					result <- err
					return
				}
				select {
				case <-ready:
					result <- nil
				case <-ctx.Done():
					result <- ctx.Err()
				}
			}))
			defer push.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			sessionDone := make(chan error, 1)
			go func() { sessionDone <- RunSession(ctx, s, "ws"+strings.TrimPrefix(push.URL, "http"), ready) }()
			select {
			case err := <-result:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			cancel()
			select {
			case <-sessionDone:
			case <-time.After(time.Second):
				t.Fatal("session did not stop")
			}
			if s.UAID != "new-uaid" || s.Endpoint != "https://push.example/new" || s.FCMToken != "" {
				t.Fatal("old registration not reset")
			}
		})
	}
}

func TestSessionDoesNotAckWhenQueueCannotPersist(t *testing.T) {
	s := testState(t)
	t.Setenv("FCM_API_KEY", "")
	t.Setenv("TC_COOKIE", "")
	queueDir := filepath.Join(t.TempDir(), "queue")
	t.Setenv("WEBHOOK_QUEUE_DIR", queueDir)
	t.Setenv("WEBHOOK_URL", "http://127.0.0.1:1")
	private, _ := s.key()
	auth, _ := b64.DecodeString(s.Auth)
	_, sender, _ := testPushKeys(t)
	body := encryptAES128GCMForTest(t, []byte("payload"), private, sender, auth, 4096)
	uaid, channel := s.UAID, s.ChannelID
	result := make(chan error, 1)
	push := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			result <- err
			return
		}
		defer c.CloseNow()
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if _, err = readPush(ctx, c); err != nil {
			result <- err
			return
		}
		// The session has already opened its queue; make the path unwritable by
		// replacing the directory with a file, even when tests run as root.
		if err = os.Rename(queueDir, queueDir+"-moved"); err != nil {
			result <- err
			return
		}
		if err = os.WriteFile(queueDir, []byte("not a directory"), 0o600); err != nil {
			result <- err
			return
		}
		if err = sendWebSocketMessage(ctx, c, msg{MessageType: "hello", Status: 200, UAID: uaid}); err != nil {
			result <- err
			return
		}
		if err = sendWebSocketMessage(ctx, c, msg{MessageType: "notification", ChannelID: channel, Version: "v1", Data: b64.EncodeToString(body)}); err != nil {
			result <- err
			return
		}
		response, err := readPush(ctx, c)
		if err == nil {
			result <- fmt.Errorf("unexpected response after failed persistence: %s", response.MessageType)
			return
		}
		if ctx.Err() != nil {
			result <- fmt.Errorf("session did not disconnect on queue failure")
			return
		}
		result <- nil
	}))
	defer push.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	err := RunSession(ctx, s, "ws"+strings.TrimPrefix(push.URL, "http"), nil)
	if err == nil || !strings.Contains(err.Error(), "persist notification") {
		t.Fatalf("session error = %v", err)
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}
