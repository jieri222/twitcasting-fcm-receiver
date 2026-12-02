package subscriptions

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"twitcasting-fcm-receiver/internal/client"
)

func TestSubscriptionHTTPRequests(t *testing.T) {
	operations := []struct {
		name   string
		method string
		call   func(Client) error
	}{
		{
			name:   "subscribe",
			method: http.MethodPut,
			call: func(tc Client) error {
				return tc.Subscribe(context.Background(), "alice")
			},
		},
		{
			name:   "unsubscribe",
			method: http.MethodDelete,
			call: func(tc Client) error {
				return tc.Unsubscribe(context.Background(), "alice")
			},
		},
	}
	responses := []struct {
		name    string
		status  int
		body    string
		wantErr string
	}{
		{name: "success", status: http.StatusOK, body: "{}"},
		{name: "unauthorized", status: http.StatusUnauthorized, body: `{"error":"unauthorized"}`, wantErr: "status=401"},
		{name: "server error", status: http.StatusInternalServerError, body: `{"error":"failed"}`, wantErr: "status=500"},
		{name: "unexpected success body", status: http.StatusOK, body: `{"unexpected":true}`, wantErr: "status=200"},
	}

	for _, operation := range operations {
		for _, response := range responses {
			t.Run(operation.name+"/"+response.name, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method != operation.method {
						t.Errorf("request method = %q, want %q", r.Method, operation.method)
					}
					if r.URL.Path != "/push/subscribe" {
						t.Errorf("request path = %q, want /push/subscribe", r.URL.Path)
					}
					if got, want := r.Header.Get("Cookie"), "tc_id=user-123; tc_ss=session-456; web_devid=device-789"; got != want {
						t.Errorf("Cookie header = %q, want %q", got, want)
					}
					if got, want := r.Header.Get("Origin"), "https://twitcasting.tv"; got != want {
						t.Errorf("Origin header = %q, want %q", got, want)
					}
					if got, want := r.Header.Get("Content-Type"), "application/json"; got != want {
						t.Errorf("Content-Type = %q, want %q", got, want)
					}

					var payload subscriptionPayload
					if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
						t.Errorf("decode request body: %v", err)
					} else if payload != (subscriptionPayload{DeviceID: "device-789", User: "alice"}) {
						t.Errorf("request payload = %#v, want device_id and user for alice", payload)
					}

					w.WriteHeader(response.status)
					_, _ = fmt.Fprint(w, response.body)
				}))
				defer server.Close()

				cookie := "tc_id=user-123; tc_ss=session-456; web_devid=device-789"
				tc := Client{
					httpClient: &client.Client{HTTPClient: server.Client(), DefaultHeaders: make(http.Header)},
					headers: http.Header{
						"Cookie":       {cookie},
						"Origin":       {"https://twitcasting.tv"},
						"Content-Type": {"application/json"},
					},
					deviceID:   "device-789",
					apiBaseURL: server.URL,
				}

				err := operation.call(tc)
				if response.wantErr == "" {
					if err != nil {
						t.Fatalf("request error = %v, want nil", err)
					}
					return
				}
				if err == nil || !strings.Contains(err.Error(), response.wantErr) {
					t.Fatalf("request error = %v, want to contain %q", err, response.wantErr)
				}
			})
		}
	}
}

func TestLoadPageHTTPRequest(t *testing.T) {
	const cookie = "tc_id=user-123; tc_ss=session-456"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("request method = %q, want GET", r.Method)
		}
		if r.URL.Path != "/notifyindex.php" {
			t.Errorf("request path = %q, want /notifyindex.php", r.URL.Path)
		}
		if got := r.Header.Get("Cookie"); got != cookie {
			t.Errorf("Cookie header = %q, want %q", got, cookie)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "<html>subscription page</html>")
	}))
	defer server.Close()

	tc := Client{
		httpClient: &client.Client{HTTPClient: server.Client(), DefaultHeaders: make(http.Header)},
		headers:    http.Header{"Cookie": {cookie}},
		webBaseURL: server.URL,
	}

	page, err := tc.loadPage(context.Background())
	if err != nil {
		t.Fatalf("loadPage() error = %v, want nil", err)
	}
	if got, want := string(page), "<html>subscription page</html>"; got != want {
		t.Fatalf("loadPage() = %q, want %q", got, want)
	}
}

func TestLoadPageRejectsLoginRedirectAndTruncatedBody(t *testing.T) {
	for _, mode := range []string{"redirect", "truncated"} {
		t.Run(mode, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if mode == "redirect" {
					if r.URL.Path == "/notifyindex.php" {
						http.Redirect(w, r, "/login", http.StatusFound)
						return
					}
					fmt.Fprint(w, "Login")
					return
				}
				w.Header().Set("Content-Length", "100")
				fmt.Fprint(w, "short")
			}))
			defer server.Close()
			tc := Client{httpClient: &client.Client{HTTPClient: server.Client()}, webBaseURL: server.URL}
			if _, err := tc.loadPage(context.Background()); err == nil {
				t.Fatal("wanted page error")
			}
		})
	}
}
