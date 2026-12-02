package fcm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"sync"
	"time"
	"twitcasting-fcm-receiver/internal/log"

	"github.com/coder/websocket"
)

type msg struct {
	MessageType  string            `json:"messageType"`
	UAID         string            `json:"uaid,omitempty"`
	ChannelID    string            `json:"channelID,omitempty"`
	ChannelIDs   []string          `json:"channelIDs,omitempty"`
	Key          string            `json:"key,omitempty"` // VAPID 公鑰 (base64url)，register 時使用
	UseWebPush   bool              `json:"use_webpush,omitempty"`
	Status       int               `json:"status,omitempty"`
	PushEndpoint string            `json:"pushEndpoint,omitempty"`
	Version      string            `json:"version,omitempty"`
	Data         string            `json:"data,omitempty"`
	Headers      map[string]string `json:"headers,omitempty"`
	Updates      []update          `json:"updates,omitempty"`
}

type update struct {
	ChannelID string `json:"channelID"`
	Version   string `json:"version"`
	Code      int    `json:"code"`
}

func sendWebSocketMessage(ctx context.Context, c *websocket.Conn, m msg) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	log.Debug("push websocket send", "message_type", m.MessageType)
	writeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return c.Write(writeCtx, websocket.MessageText, b)
}

func RunSession(ctx context.Context, s *State, url string, ready chan<- struct{}) error {
	return runSession(ctx, s, url, ready, NewFCMClient(), time.Minute)
}

func runSession(ctx context.Context, s *State, url string, ready chan<- struct{}, fc FCMClient, registrationInterval time.Duration) error {
	ctx, cancel := context.WithCancel(ctx)
	var workers sync.WaitGroup
	defer func() { cancel(); workers.Wait() }()
	started := time.Now()
	phase := "loading push state"
	lastMessageType := ""
	log.Debug("push websocket session starting")

	if err := s.validate(); err != nil {
		return err
	}
	priv, err := s.key()
	if err != nil {
		return err
	}
	auth, err := b64.DecodeString(s.Auth)
	if err != nil {
		return err
	}
	var queue *outbox
	if target := os.Getenv("WEBHOOK_URL"); target != "" {
		queue, err = newOutbox(target)
		if err != nil {
			return err
		}
		workers.Add(1)
		go func() { defer workers.Done(); queue.run(ctx) }()
	}
	uaid := s.UAID

	phase = "connecting"
	c, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{
		HTTPClient: http.DefaultClient,
		HTTPHeader: http.Header{"Origin": {"https://updates.push.services.mozilla.com"}},
		OnPingReceived: func(_ context.Context, payload []byte) bool {
			log.Debug("websocket control ping received; auto pong enabled",
				"payload", fmt.Sprintf("%q", payload),
				"payload_len", len(payload),
			)
			return true // Keep coder/websocket's automatic Pong response enabled.
		},
		OnPongReceived: func(_ context.Context, payload []byte) {
			log.Debug("websocket control pong received",
				"payload", fmt.Sprintf("%q", payload),
				"payload_len", len(payload),
			)
		},
	})
	if err != nil {
		return err
	}
	phase = "connected"
	log.Debug("push websocket connected")
	defer c.CloseNow()
	c.SetReadLimit(1 << 20)

	hello := msg{MessageType: "hello", UseWebPush: true, UAID: s.UAID, ChannelIDs: []string{}}
	if s.Endpoint != "" {
		hello.ChannelIDs = []string{s.ChannelID}
	}
	if err := sendWebSocketMessage(ctx, c, hello); err != nil {
		return err
	}
	phase = "waiting for server message"
	handshakeCtx, finishHandshake := context.WithTimeout(ctx, 30*time.Second)
	defer finishHandshake()
	transportReady := false

	// Application-level keepalive used by the legacy Mozilla Push protocol.
	pongCh := make(chan struct{}, 1)
	markPong := func() {
		select {
		case pongCh <- struct{}{}:
		default:
		}
	}
	workers.Add(1)
	go func() {
		defer workers.Done()
		t := time.NewTicker(4 * time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				log.Debug("push websocket send keepalive", "payload", "{}")
				writeCtx, done := context.WithTimeout(ctx, 10*time.Second)
				err := c.Write(writeCtx, websocket.MessageText, []byte("{}"))
				done()
				if err != nil {
					log.Warn("push websocket keepalive failed", "error", err)
					_ = c.CloseNow()
					return
				}
				sentAt := time.Now()
				timeout := time.NewTimer(10 * time.Second)
				select {
				case <-ctx.Done():
					timeout.Stop()
					return
				case <-pongCh:
					timeout.Stop()
					log.Debug("push application ping acknowledged", "round_trip", time.Since(sentAt).Round(time.Millisecond))
				case <-timeout.C:
					log.Warn("push application ping timed out", "timeout", 10*time.Second)
					_ = c.CloseNow()
					return
				}
			}
		}
	}()

	registrationNeeded := make(chan struct{}, 1)
	requestRegistration := func() {
		select {
		case registrationNeeded <- struct{}{}:
		default:
		}
	}
	workers.Add(1)
	go func() {
		defer workers.Done()
		defer fc.Client.HTTPClient.CloseIdleConnections()
		ticker := time.NewTicker(registrationInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-registrationNeeded:
			case <-ticker.C:
			}
			s.mu.Lock()
			err := fc.ensureFCM(ctx, s, priv)
			s.mu.Unlock()
			if err != nil && ctx.Err() == nil {
				log.Warn("registration pending; will retry without disconnecting push", "error", err)
			}
		}
	}()
	for {
		// An idle push session can go longer than 15 minutes without an
		// application message. The periodic application ping checks liveness;
		// use the session context here so an idle connection is not mistaken
		// for a failed one.
		readCtx := ctx
		if !transportReady {
			readCtx = handshakeCtx
		}
		_, raw, err := c.Read(readCtx)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			status := websocket.CloseStatus(err)
			log.Error("push websocket read failed",
				"error", err,
				"close_status", status,
				"phase", phase,
				"last_message_type", lastMessageType,
				"session_for", time.Since(started).Round(time.Second),
			)
			return err
		}
		log.Debug("push websocket frame received", "bytes", len(raw))
		if string(raw) == "{}" {
			markPong()
			continue
		}
		var m msg
		if err := json.Unmarshal(raw, &m); err != nil {
			log.Error("bad push websocket json", "error", err)
			continue
		}
		lastMessageType = m.MessageType
		phase = "handling " + m.MessageType

		switch m.MessageType {
		case "hello":
			if m.Status != 200 || m.UAID == "" {
				return fmt.Errorf("invalid push hello: status %d", m.Status)
			}
			s.mu.Lock()
			log.Debug("push session hello received")
			log.Debug("push hello state",
				"uaid_changed", m.UAID != s.UAID,
				"endpoint_exists", s.Endpoint != "",
				"fcm_token_exists", s.FCMToken != "",
			)
			if m.UAID != s.UAID {
				// 新帳號或伺服器端已重置：舊 endpoint 失效
				s.UAID, s.Endpoint, s.FCMToken = m.UAID, "", ""
				if err := s.save(); err != nil {
					s.mu.Unlock()
					return fmt.Errorf("save state after push hello: %w", err)
				}
			}
			uaid = s.UAID
			needsEndpoint := s.Endpoint == ""
			s.mu.Unlock()
			if needsEndpoint {
				if err := sendWebSocketMessage(ctx, c, msg{MessageType: "register", ChannelID: s.ChannelID, Key: os.Getenv("VAPID_KEY")}); err != nil {
					return err
				}
			}
			if !needsEndpoint {
				requestRegistration()
				transportReady = true
				finishHandshake()
				signalReady(ready)
			}
			phase = "session ready"
		case "register":
			if m.Status != 200 {
				return fmt.Errorf("register failed: status %d", m.Status)
			}
			if m.ChannelID != s.ChannelID || m.PushEndpoint == "" {
				return fmt.Errorf("invalid push registration response")
			}
			s.mu.Lock()
			s.Endpoint = m.PushEndpoint
			if err := s.save(); err != nil {
				s.mu.Unlock()
				return fmt.Errorf("save state after push register: %w", err)
			}
			s.mu.Unlock()
			log.Info("push endpoint registered")
			requestRegistration()
			transportReady = true
			finishHandshake()
			signalReady(ready)
			phase = "session ready"
		case "notification":
			if m.ChannelID != s.ChannelID || m.Version == "" {
				return fmt.Errorf("notification has invalid channel or version")
			}
			log.Debug("push notification received")
			if m.Data != "" {
				body, err := b64.DecodeString(m.Data)
				if err == nil {
					var plain []byte
					if m.Headers["encoding"] == "aesgcm" {
						plain, err = decryptAESGCM(body, m.Headers, priv, auth)
					} else {
						plain, err = decrypt(body, priv, auth)
					}
					if err == nil {
						if queue != nil {
							if m.ChannelID == "" || m.Version == "" {
								return fmt.Errorf("notification is missing delivery identity")
							}
							fresh, saveErr := queue.enqueue(fingerprint(uaid, m.ChannelID, m.Version), plain)
							if saveErr != nil {
								return fmt.Errorf("persist notification before ack: %w", saveErr)
							}
							if fresh {
								fmt.Printf("%s\n", plain)
							}
						} else {
							fmt.Printf("%s\n", plain)
						}
						log.Info("notification decrypted", "payload_bytes", len(plain))
					}
				}
				if err != nil {
					log.Error("decrypt failed", "error", err) // 仍然 ack，避免無限重送
				}
			}
			ack := msg{MessageType: "ack", Updates: []update{{m.ChannelID, m.Version, 100}}}
			if err := sendWebSocketMessage(ctx, c, ack); err != nil {
				return err
			}
			phase = "session ready"
		case "ping":
			// Autopush can reply to the application's {} ping with this
			// application-level pong. Firefox treats it as a ping response.
			markPong()
			phase = "session ready"
		}
	}
}

func signalReady(ready chan<- struct{}) {
	if ready != nil {
		select {
		case ready <- struct{}{}:
		default:
		}
	}
	log.Info("push transport ready")
}
