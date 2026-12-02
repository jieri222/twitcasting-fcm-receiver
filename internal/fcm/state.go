package fcm

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"sync"
	"time"

	"github.com/google/uuid"
)

var b64 = base64.RawURLEncoding

// ---------- state ----------

type State struct {
	mu                     sync.Mutex
	persist                func(*State) error
	FCMUpdatedAt           time.Time `json:"fcm_updated_at,omitempty"`
	FCMConfigHash          string    `json:"fcm_config_hash,omitempty"`
	InstallationConfigHash string    `json:"installation_config_hash,omitempty"`
	SiteAccount            string    `json:"site_account,omitempty"`
	SiteDevice             string    `json:"site_device,omitempty"`
	UAID                   string    `json:"uaid"`
	ChannelID              string    `json:"channel_id"`
	Endpoint               string    `json:"endpoint"`
	Priv                   string    `json:"priv"` // base64url raw P-256 private key
	Auth                   string    `json:"auth"` // base64url 16 bytes

	FID          string `json:"fid,omitempty"`           // Firebase Installation ID
	RefreshToken string `json:"refresh_token,omitempty"` // Installations refresh token
	FCMToken     string `json:"fcm_token,omitempty"`
	SiteToken    string `json:"site_token,omitempty"` // 已回報給網站的 FCM token
}

func statePath() string {
	if p := os.Getenv("STATE_FILE"); p != "" {
		return p
	}
	return "state.json" // 容器內由 Containerfile 的 STATE_FILE 覆蓋為 /data/state.json
}

func LoadState() (*State, error) {
	b, err := os.ReadFile(statePath())
	if err == nil {
		var s State
		if err := json.Unmarshal(b, &s); err != nil {
			return nil, err
		}
		if err := s.validate(); err != nil {
			return nil, fmt.Errorf("invalid push state: %w", err)
		}
		return &s, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	k, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	auth := make([]byte, 16)
	rand.Read(auth)
	s := &State{
		ChannelID: uuid.NewString(),
		Priv:      b64.EncodeToString(k.Bytes()),
		Auth:      b64.EncodeToString(auth),
	}
	return s, s.save()
}

func (s *State) save() error {
	if s.persist != nil {
		return s.persist(s)
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(statePath(), b)
}

func (s *State) key() (*ecdh.PrivateKey, error) {
	raw, err := b64.DecodeString(s.Priv)
	if err != nil {
		return nil, err
	}
	return ecdh.P256().NewPrivateKey(raw)
}

// validate rejects corrupt credentials before a session can acknowledge messages.
func (s *State) validate() error {
	if _, err := s.key(); err != nil {
		return fmt.Errorf("private key: %w", err)
	}
	auth, err := b64.DecodeString(s.Auth)
	if err != nil || len(auth) != 16 {
		return errors.New("auth must be base64url encoding of 16 bytes")
	}
	if _, err := uuid.Parse(s.ChannelID); err != nil {
		return errors.New("channel_id must be a UUID")
	}
	if (s.FID == "") != (s.RefreshToken == "") {
		return errors.New("installation ID and refresh token must be present together")
	}
	if s.Endpoint != "" {
		u, err := url.Parse(s.Endpoint)
		if err != nil || u.Scheme != "https" || u.Host == "" || s.UAID == "" {
			return errors.New("endpoint requires an HTTPS URL and UAID")
		}
	}
	if s.FCMToken != "" && s.Endpoint == "" {
		return errors.New("FCM token requires a push endpoint")
	}
	return nil
}
