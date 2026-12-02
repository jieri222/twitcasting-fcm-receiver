package fcm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"twitcasting-fcm-receiver/internal/log"
)

func runGoogleSession(ctx context.Context, path string, cfg *fcmConfig, client googleClient) error {
	ctx, cancel := context.WithCancel(ctx)
	var workers sync.WaitGroup
	defer func() { cancel(); workers.Wait(); client.fcm.Client.HTTPClient.CloseIdleConnections() }()
	store, err := openGoogleStore(path)
	if err != nil {
		return err
	}
	registrationCtx, finish := context.WithTimeout(ctx, 45*time.Second)
	s, err := client.prepare(registrationCtx, store, cfg)
	finish()
	if err != nil {
		return err
	}
	// Rebind on startup/reconnect: the same TwitCasting device may have
	// been switched to the other backend since this state was last used.
	s.SiteToken = ""
	private, err := s.key()
	if err != nil {
		return err
	}
	auth, err := b64.DecodeString(s.Auth)
	if err != nil {
		return err
	}
	// Snapshot device fields before the registration worker starts persisting.
	identity := store.record
	identity.PersistentIDs = append([]string(nil), identity.PersistentIDs...)
	var queue *outbox
	if target := os.Getenv("WEBHOOK_URL"); target != "" {
		queue, err = newOutboxAt(target, path+".outbox")
		if err != nil {
			return err
		}
		workers.Add(1)
		go func() { defer workers.Done(); queue.run(ctx) }()
	}
	workers.Add(1)
	go func() {
		defer workers.Done()
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			// Use the captured settings rather than re-reading mutable environment.
			err := client.fcm.ensureFCMConfig(ctx, s, private, cfg)
			if err != nil && ctx.Err() == nil {
				log.Warn("Google FCM/site registration pending; will retry", "error", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	dialCtx, finishDial := context.WithTimeout(ctx, 15*time.Second)
	conn, err := client.dial(dialCtx)
	finishDial()
	if err != nil {
		return err
	}
	err = runMCS(ctx, conn, identity, mcsCallbacks{
		login: func() error {
			err := store.update(func(r *googleRecord) { r.PersistentIDs = nil })
			if err == nil {
				log.Info("Google MCS transport ready")
			}
			return err
		},
		remember: store.remember,
		message: func(m mcsMessage) error {
			if m.headers["message_type"] == "deleted_messages" {
				log.Warn("Google reports expired or deleted notifications")
				return nil
			}
			if subtype := m.headers["subtype"]; subtype != "" && subtype != identity.Subtype {
				return fmt.Errorf("Google notification subtype does not match receiver")
			}
			var plain []byte
			encoding := m.headers["content-encoding"]
			if encoding == "aesgcm" || (encoding == "" && m.headers["crypto-key"] != "" && m.headers["encryption"] != "") {
				plain, err = decryptAESGCM(m.body, map[string]string{"crypto_key": m.headers["crypto-key"], "encryption": m.headers["encryption"]}, private, auth)
			} else if encoding == "" || encoding == "aes128gcm" {
				plain, err = decrypt(m.body, private, auth)
			} else {
				return fmt.Errorf("unsupported Google content encoding")
			}
			if err != nil {
				return fmt.Errorf("decrypt Google notification: %w", err)
			}
			fresh := true
			if queue != nil {
				fresh, err = queue.enqueue(fingerprint("google", fmt.Sprintf("%d", identity.AndroidID), m.id), plain)
				if err != nil {
					return fmt.Errorf("persist Google notification before ACK: %w", err)
				}
			}
			if fresh {
				if _, err = fmt.Printf("%s\n", plain); err != nil {
					return err
				}
			}
			log.Info("Google notification decrypted", "payload_bytes", len(plain))
			return nil
		},
	}, mcsOptions{heartbeat: client.heartbeat})
	if errors.Is(err, errGoogleAuthentication) {
		if saveErr := store.update(func(r *googleRecord) { r.ResetDevice = true }); saveErr != nil {
			return fmt.Errorf("persist rejected Google device: %w", saveErr)
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}
