package fcm

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/encoding/protowire"
)

const googleServerKey = "BDOU99-h67HcA6JeFXHbSNMu7e2yNNu3RzoMj8TM4W88jITfq7ZmPvIM1Iv-4_l2LxQcYwhqby2xGpWwzjfAnG4"
const googleChromeVersion = "94.0.4606.51"

type googleClient struct {
	fcm                     FCMClient
	checkinURL, registerURL string
	dial                    func(context.Context) (net.Conn, error)
	heartbeat               time.Duration
}

func newGoogleClient() googleClient {
	return googleClient{fcm: NewFCMClient(), checkinURL: "https://android.clients.google.com/checkin", registerURL: "https://android.clients.google.com/c2dm/register3", heartbeat: time.Minute,
		dial: func(ctx context.Context) (net.Conn, error) {
			d := tls.Dialer{NetDialer: &net.Dialer{Timeout: 15 * time.Second}, Config: &tls.Config{MinVersion: tls.VersionTLS12}}
			return d.DialContext(ctx, "tcp", "mtalk.google.com:5228")
		}}
}

func (c googleClient) post(ctx context.Context, target, contentType string, body []byte, authorization string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", contentType)
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	resp, err := c.fcm.Client.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, &HTTPError{Status: resp.StatusCode, Method: http.MethodPost, URL: req.URL.Host}
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	if err != nil {
		return nil, err
	}
	if len(b) > 1<<20 {
		return nil, fmt.Errorf("Google registration response exceeds 1 MiB")
	}
	return b, nil
}

func checkinRequest(id, token uint64) []byte {
	chrome := wireInt(nil, 1, 3)
	chrome = wireString(chrome, 2, googleChromeVersion)
	chrome = wireInt(chrome, 3, 1)
	checkin := wireInt(nil, 12, 3)
	checkin = wireBytes(checkin, 13, chrome)
	body := wireBytes(nil, 4, checkin)
	body = wireInt(body, 14, 3)
	body = wireInt(body, 22, 0)
	if id != 0 {
		body = wireInt(body, 2, id)
		body = wireFixed(body, 13, token)
	}
	return body
}

func (c googleClient) checkin(ctx context.Context, id, token uint64) (uint64, uint64, error) {
	b, err := c.post(ctx, c.checkinURL, "application/x-protobuf", checkinRequest(id, token), "")
	if err != nil {
		return 0, 0, err
	}
	fields, err := wireFields(b)
	if err != nil {
		return 0, 0, err
	}
	var android, security uint64
	for _, f := range fields {
		if f.kind != protowire.Fixed64Type {
			continue
		}
		if f.number == 7 {
			android = f.value
		}
		if f.number == 8 {
			security = f.value
		}
	}
	if android == 0 || security == 0 {
		return 0, 0, fmt.Errorf("Google check-in returned incomplete device credentials")
	}
	return android, security, nil
}

func (c googleClient) registerDevice(ctx context.Context, r *googleRecord, cfg *fcmConfig) error {
	sender := cfg.VAPIDKey
	if sender == "" {
		sender = googleServerKey
	}
	r.Subtype = "wp:twitcasting-fcm-receiver#" + uuid.NewString()
	form := url.Values{"app": {"org.chromium.linux"}, "X-subtype": {r.Subtype}, "device": {strconv.FormatUint(r.AndroidID, 10)}, "sender": {sender}}
	b, err := c.post(ctx, c.registerURL, "application/x-www-form-urlencoded", []byte(form.Encode()), fmt.Sprintf("AidLogin %d:%d", r.AndroidID, r.SecurityToken))
	if err != nil {
		return err
	}
	values, err := url.ParseQuery(strings.TrimSpace(string(b)))
	if err != nil {
		return fmt.Errorf("invalid Google device registration response")
	}
	if values.Get("Error") != "" || values.Get("token") == "" {
		return fmt.Errorf("Google device registration rejected or returned an empty token")
	}
	r.GCMToken = values.Get("token")
	return nil
}

func (c googleClient) prepare(ctx context.Context, g *googleStore, cfg *fcmConfig) (*State, error) {
	hash := fingerprint("google-mcs-v1", cfg.APIKey, cfg.ProjectID, cfg.AppID, cfg.VAPIDKey)
	r := g.record
	fresh := r.Version == 0 || r.ConfigHash != hash || r.ResetDevice
	if fresh {
		r = googleRecord{Version: googleStateVersion, ConfigHash: hash}
	}
	id, security, err := c.checkin(ctx, r.AndroidID, r.SecurityToken)
	var status *HTTPError
	if errors.As(err, &status) && (status.Status == 401 || status.Status == 403) && !fresh {
		r = googleRecord{Version: googleStateVersion, ConfigHash: hash}
		fresh = true
		id, security, err = c.checkin(ctx, 0, 0)
	}
	if err != nil {
		return nil, fmt.Errorf("Google check-in: %w", err)
	}
	if id != r.AndroidID {
		fresh = true
		r.GCMToken = ""
		r.PersistentIDs = nil
	}
	r.AndroidID, r.SecurityToken = id, security
	if r.GCMToken == "" {
		if err = c.registerDevice(ctx, &r, cfg); err != nil {
			return nil, err
		}
		fresh = true
	}
	if fresh {
		s, err := newGooglePush(r)
		if err != nil {
			return nil, err
		}
		r.Push, err = json.Marshal(s)
		if err != nil {
			return nil, err
		}
		r.ResetDevice = false
	}
	if err = g.update(func(next *googleRecord) { *next = r }); err != nil {
		return nil, err
	}
	return g.pushState()
}
