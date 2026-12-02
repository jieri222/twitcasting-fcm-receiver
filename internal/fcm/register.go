package fcm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

func (fc FCMClient) registerFCM(ctx context.Context, c *fcmConfig, s *State, p256dh []byte) error {
	installationHash := fingerprint(c.APIKey, c.ProjectID, c.AppID)
	if s.InstallationConfigHash != installationHash {
		s.FID, s.RefreshToken = "", ""
		s.InstallationConfigHash = installationHash
	}
	previousFID := s.FID
	tok, err := fc.installAuthToken(ctx, c, s)
	if err != nil {
		return fmt.Errorf("installations: %w", err)
	}
	web := map[string]string{
		"endpoint": s.Endpoint,
		"auth":     s.Auth,
		"p256dh":   b64.EncodeToString(p256dh),
	}
	if c.VAPIDKey != "" {
		web["applicationPubKey"] = c.VAPIDKey
	}
	var r struct {
		Token string `json:"token"`
	}
	hdr := http.Header{
		"x-goog-api-key":                     {c.APIKey},
		"x-goog-firebase-installations-auth": {"FIS " + tok},
	}
	baseURL := fc.registrationsBaseURL
	if baseURL == "" {
		baseURL = defaultRegistrationsBaseURL
	}
	endpoint := fmt.Sprintf("%s/projects/%s/registrations", baseURL, c.ProjectID)
	hash := registrationHash(c, s, p256dh)
	method := http.MethodPost
	if s.FCMToken != "" && s.FCMConfigHash == hash && previousFID == s.FID {
		method = http.MethodPatch
		endpoint += "/" + url.PathEscape(s.FCMToken)
	}
	err = fc.doJSONMethod(ctx, method, endpoint, hdr, map[string]any{"web": web}, &r)
	var httpErr *HTTPError
	if method == http.MethodPatch && errors.As(err, &httpErr) && httpErr.Status == http.StatusNotFound {
		endpoint = fmt.Sprintf("%s/projects/%s/registrations", baseURL, c.ProjectID)
		err = fc.doJSON(ctx, endpoint, hdr, map[string]any{"web": web}, &r)
	}
	if err != nil {
		return fmt.Errorf("registrations: %w", err)
	}
	if r.Token == "" {
		return fmt.Errorf("registrations: empty token")
	}
	previousToken, previousHash, previousTime := s.FCMToken, s.FCMConfigHash, s.FCMUpdatedAt
	s.FCMToken = r.Token
	s.FCMConfigHash, s.FCMUpdatedAt = hash, time.Now().UTC()
	if err := s.save(); err != nil {
		s.FCMToken, s.FCMConfigHash, s.FCMUpdatedAt = previousToken, previousHash, previousTime
		return err
	}
	return nil
}
