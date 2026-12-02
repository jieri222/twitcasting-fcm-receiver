package fcm

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/google/uuid"
)

const googleStateVersion = 1

type googleRecord struct {
	Version       int             `json:"version"`
	ConfigHash    string          `json:"config_hash"`
	AndroidID     uint64          `json:"android_id"`
	SecurityToken uint64          `json:"security_token"`
	GCMToken      string          `json:"gcm_token"`
	Subtype       string          `json:"subtype"`
	Push          json.RawMessage `json:"push"`
	PersistentIDs []string        `json:"persistent_ids,omitempty"`
	ResetDevice   bool            `json:"reset_device,omitempty"`
}

type googleStore struct {
	mu     sync.Mutex
	path   string
	record googleRecord
}

func openGoogleStore(path string) (*googleStore, error) {
	g := &googleStore{path: path}
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return g, nil
	}
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(b, &g.record); err != nil {
		return nil, fmt.Errorf("invalid Google state: %w", err)
	}
	r := &g.record
	if r.Version != googleStateVersion || r.ConfigHash == "" || r.AndroidID == 0 || r.SecurityToken == 0 || r.GCMToken == "" || r.Subtype == "" {
		return nil, fmt.Errorf("invalid Google device state")
	}
	s, err := g.pushState()
	if err == nil && (s.UAID != fmt.Sprintf("google-%d", r.AndroidID) || s.Endpoint != "https://fcm.googleapis.com/fcm/send/"+r.GCMToken || len(r.PersistentIDs) > 256) {
		err = fmt.Errorf("Google device and push state do not match")
	}
	if err != nil {
		return nil, err
	}
	return g, nil
}

func (g *googleStore) update(change func(*googleRecord)) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	next := g.record
	next.PersistentIDs = append([]string(nil), g.record.PersistentIDs...)
	change(&next)
	b, err := json.MarshalIndent(&next, "", "  ")
	if err != nil {
		return err
	}
	if err = atomicWrite(g.path, b); err != nil {
		return err
	}
	g.record = next
	return nil
}

func (g *googleStore) pushState() (*State, error) {
	var s State
	if err := json.Unmarshal(g.record.Push, &s); err != nil {
		return nil, fmt.Errorf("invalid Google push state: %w", err)
	}
	if err := s.validate(); err != nil {
		return nil, fmt.Errorf("invalid Google push state: %w", err)
	}
	// The registration worker owns s. Other workers only serialize this immutable
	// JSON snapshot under g.mu, so saving persistent IDs never races with HTTP.
	s.persist = func(s *State) error {
		b, err := json.Marshal(s)
		if err != nil {
			return err
		}
		return g.update(func(r *googleRecord) { r.Push = b })
	}
	return &s, nil
}

func newGooglePush(identity googleRecord) (*State, error) {
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	auth := make([]byte, 16)
	if _, err = rand.Read(auth); err != nil {
		return nil, err
	}
	return &State{UAID: fmt.Sprintf("google-%d", identity.AndroidID), ChannelID: uuid.NewString(), Endpoint: "https://fcm.googleapis.com/fcm/send/" + identity.GCMToken, Priv: b64.EncodeToString(key.Bytes()), Auth: b64.EncodeToString(auth)}, nil
}

func (g *googleStore) remember(id string) error {
	return g.update(func(r *googleRecord) {
		for _, existing := range r.PersistentIDs {
			if existing == id {
				return
			}
		}
		r.PersistentIDs = append(r.PersistentIDs, id)
		// Selective ACKs are sent per message. Retain a bounded crash/reconnect
		// history; a failed ACK ends the session before processing another message.
		if len(r.PersistentIDs) > 256 {
			r.PersistentIDs = r.PersistentIDs[len(r.PersistentIDs)-256:]
		}
	})
}

func googlePath() (string, error) {
	path := os.Getenv("GOOGLE_STATE_FILE")
	if path == "" {
		path = statePath() + ".google.json"
	}
	googleAbs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	mozillaAbs, err := filepath.Abs(statePath())
	if err != nil {
		return "", err
	}
	if googleAbs == mozillaAbs {
		return "", fmt.Errorf("GOOGLE_STATE_FILE must differ from STATE_FILE")
	}
	return path, nil
}

// NewGoogleReceiver validates local settings without registering or contacting
// TwitCasting. Registration happens only when RunSession is called.
func NewGoogleReceiver() (*GoogleReceiver, error) {
	cfg := fcmConfigFromEnv()
	if cfg == nil {
		return nil, fmt.Errorf("Google backend requires FCM_API_KEY, FCM_PROJECT_ID and FCM_APP_ID")
	}
	if cfg.VAPIDKey == googleServerKey {
		cfg.VAPIDKey = ""
	}
	path, err := googlePath()
	if err != nil {
		return nil, err
	}
	if _, err := openGoogleStore(path); err != nil {
		return nil, err
	}
	return &GoogleReceiver{cfg: cfg, path: path}, nil
}

type GoogleReceiver struct {
	cfg  *fcmConfig
	path string
}

func (g *GoogleReceiver) RunSession(ctx context.Context) error {
	return runGoogleSession(ctx, g.path, g.cfg, newGoogleClient())
}
