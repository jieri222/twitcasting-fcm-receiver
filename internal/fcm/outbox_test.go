package fcm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestOutboxPersistsRetriesAndDeduplicates(t *testing.T) {
	t.Setenv("WEBHOOK_QUEUE_DIR", t.TempDir())
	var calls atomic.Int32
	var identity string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if r.Header.Get("Content-Type") != "application/octet-stream" {
			t.Error("wrong content type")
		}
		key := r.Header.Get("Idempotency-Key")
		if key == "" {
			t.Error("missing delivery identity")
		}
		if n == 1 {
			identity = key
		} else if identity != key {
			t.Error("retry changed identity")
		}
		payload, _ := io.ReadAll(r.Body)
		if string(payload) != "payload" {
			t.Error("wrong payload")
		}
		if n == 1 {
			w.WriteHeader(500)
		}
	}))
	defer server.Close()
	q, err := newOutbox(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	if fresh, err := q.enqueue("notification", []byte("payload")); err != nil || !fresh {
		t.Fatalf("enqueue = %v, %v", fresh, err)
	}
	if err := q.deliverPending(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatal("missing first attempt")
	}
	// A new outbox instance represents a process restart.
	q, err = newOutbox(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	if fresh, err := q.enqueue("notification", []byte("payload")); err != nil || fresh {
		t.Fatalf("duplicate enqueue = %v, %v", fresh, err)
	}
	if err := q.deliverPending(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatal("backoff ignored")
	}
	path := filepath.Join(q.dir, fingerprint(q.target, "notification")+".json")
	b, _ := os.ReadFile(path)
	var entry outboxEntry
	if err := json.Unmarshal(b, &entry); err != nil {
		t.Fatal(err)
	}
	if entry.Attempts != 1 || entry.DeliveredAt.IsZero() == false {
		t.Fatal("failed delivery not retained")
	}
	entry.NextAttempt = time.Now().Add(-time.Second)
	if err := q.save(path, &entry); err != nil {
		t.Fatal(err)
	}
	if err := q.deliverPending(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatal("pending delivery not retried")
	}
	if err := q.deliverPending(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatal("delivered entry sent again")
	}
	b, _ = os.ReadFile(path)
	entry = outboxEntry{}
	if err := json.Unmarshal(b, &entry); err != nil {
		t.Fatal(err)
	}
	if entry.DeliveredAt.IsZero() || len(entry.Payload) != 0 {
		t.Fatal("receipt should retain identity without payload")
	}
	info, _ := os.Stat(path)
	if info.Mode().Perm() != 0o600 {
		t.Fatal("queue permissions")
	}
}

func TestOutboxCancellationLeavesPendingDelivery(t *testing.T) {
	t.Setenv("WEBHOOK_QUEUE_DIR", t.TempDir())
	entered := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		close(entered)
		<-r.Context().Done()
	}))
	defer server.Close()
	q, err := newOutbox(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.enqueue("id", []byte("payload")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- q.deliverPending(ctx) }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("request did not start")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("delivery did not stop")
	}
	b, err := os.ReadFile(filepath.Join(q.dir, fingerprint(q.target, "id")+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var entry outboxEntry
	if err := json.Unmarshal(b, &entry); err != nil {
		t.Fatal(err)
	}
	if !entry.DeliveredAt.IsZero() || string(entry.Payload) != "payload" {
		t.Fatal("cancelled delivery was lost")
	}
}

func TestOutboxCorruptEntryDoesNotBlockOtherDeliveries(t *testing.T) {
	t.Setenv("WEBHOOK_QUEUE_DIR", t.TempDir())
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++ }))
	defer server.Close()
	q, err := newOutbox(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = q.enqueue("valid", []byte("payload")); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(q.dir, "000-corrupt.json"), []byte("not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err = q.deliverPending(context.Background()); err == nil {
		t.Fatal("corrupt entry must be reported")
	}
	if calls != 1 {
		t.Fatal("corrupt entry blocked valid delivery")
	}
	path := filepath.Join(q.dir, fingerprint(q.target, "another")+".json")
	if err = os.WriteFile(path, []byte("not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = q.enqueue("another", []byte("payload")); err == nil {
		t.Fatal("corrupt existing entry must not be acknowledged")
	}
}
