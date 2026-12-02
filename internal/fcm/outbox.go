package fcm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"twitcasting-fcm-receiver/internal/log"
)

type outboxEntry struct {
	ID          string    `json:"id"`
	URL         string    `json:"url"`
	Payload     []byte    `json:"payload,omitempty"`
	Attempts    int       `json:"attempts"`
	NextAttempt time.Time `json:"next_attempt"`
	DeliveredAt time.Time `json:"delivered_at,omitempty"`
}

// One worker per session; pending entries survive reconnects and process exits.
// A receipt suppresses server redeliveries for seven days after HTTP success.
type outbox struct {
	mu          sync.Mutex
	dir, target string
	client      *http.Client
}

func newOutbox(target string) (*outbox, error) { return newOutboxAt(target, statePath()+".outbox") }

func newOutboxAt(target, defaultDirectory string) (*outbox, error) {
	u, err := url.Parse(target)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("WEBHOOK_URL must be an HTTP(S) URL")
	}
	dir := os.Getenv("WEBHOOK_QUEUE_DIR")
	if dir == "" {
		dir = defaultDirectory
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return &outbox{dir: dir, target: target, client: &http.Client{Timeout: 15 * time.Second}}, nil
}

func (q *outbox) enqueue(identity string, payload []byte) (bool, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	id := fingerprint(q.target, identity)
	path := filepath.Join(q.dir, id+".json")
	if b, err := os.ReadFile(path); err == nil {
		var existing outboxEntry
		if err := json.Unmarshal(b, &existing); err != nil {
			return false, fmt.Errorf("existing webhook queue entry is corrupt: %w", err)
		}
		if existing.ID != id || existing.URL != q.target || (existing.DeliveredAt.IsZero() && !bytes.Equal(existing.Payload, payload)) {
			return false, fmt.Errorf("existing webhook queue entry does not match notification")
		}
		return false, atomicWrite(path, b)
	} else if !os.IsNotExist(err) {
		return false, err
	}
	entry := outboxEntry{ID: id, URL: q.target, Payload: payload, NextAttempt: time.Now().UTC()}
	return true, q.save(path, &entry)
}

func (q *outbox) save(path string, entry *outboxEntry) error {
	b, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	return atomicWrite(path, b)
}

func (q *outbox) run(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		if err := q.deliverPending(ctx); err != nil && ctx.Err() == nil {
			log.Warn("webhook queue processing failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (q *outbox) deliverPending(ctx context.Context) error {
	files, err := os.ReadDir(q.dir)
	if err != nil {
		return err
	}
	var failures []error
	for _, file := range files {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if file.IsDir() || !strings.HasSuffix(file.Name(), ".json") {
			continue
		}
		path := filepath.Join(q.dir, file.Name())
		q.mu.Lock()
		b, err := os.ReadFile(path)
		var entry outboxEntry
		if err == nil {
			err = json.Unmarshal(b, &entry)
		}
		q.mu.Unlock()
		if err != nil {
			failures = append(failures, fmt.Errorf("read webhook queue entry %s: %w", file.Name(), err))
			continue
		}
		if entry.ID == "" || file.Name() != entry.ID+".json" || entry.URL == "" {
			failures = append(failures, fmt.Errorf("invalid webhook queue entry %s", file.Name()))
			continue
		}
		if !entry.DeliveredAt.IsZero() {
			if time.Since(entry.DeliveredAt) > 7*24*time.Hour {
				q.mu.Lock()
				err = os.Remove(path)
				q.mu.Unlock()
				if err != nil {
					return err
				}
			}
			continue
		}
		if time.Now().Before(entry.NextAttempt) {
			continue
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, entry.URL, bytes.NewReader(entry.Payload))
		if err == nil {
			req.Header.Set("Content-Type", "application/octet-stream")
			req.Header.Set("Idempotency-Key", entry.ID)
			var resp *http.Response
			resp, err = q.client.Do(req)
			if err == nil {
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
				resp.Body.Close()
				if resp.StatusCode/100 != 2 {
					err = fmt.Errorf("HTTP %d", resp.StatusCode)
				}
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			entry.Attempts++
			delay := time.Second << min(entry.Attempts, 8)
			entry.NextAttempt = time.Now().Add(delay).UTC()
			log.Warn("webhook delivery will retry", "notification_id", entry.ID, "attempt", entry.Attempts, "retry_in", delay)
		} else {
			entry.DeliveredAt = time.Now().UTC()
			entry.Payload = nil
			log.Info("webhook delivered", "notification_id", entry.ID)
		}
		q.mu.Lock()
		saveErr := q.save(path, &entry)
		q.mu.Unlock()
		if saveErr != nil {
			return saveErr
		}
	}
	return errors.Join(failures...)
}
