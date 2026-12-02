package fcm

import (
	"context"
	"crypto/ecdh"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"time"
	"twitcasting-fcm-receiver/internal/client"
	"twitcasting-fcm-receiver/internal/log"
)

// Called by the registration worker, independently of notification delivery.
const registrationMaxAge = 7 * 24 * time.Hour

func fingerprint(values ...string) string {
	b, _ := json.Marshal(values)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func registrationHash(c *fcmConfig, s *State, public []byte) string {
	return fingerprint(c.APIKey, c.ProjectID, c.AppID, c.VAPIDKey, s.Endpoint, s.Auth, b64.EncodeToString(public))
}
func (fc FCMClient) ensureFCM(ctx context.Context, s *State, priv *ecdh.PrivateKey) error {
	return fc.ensureFCMConfig(ctx, s, priv, fcmConfigFromEnv())
}

func (fc FCMClient) ensureFCMConfig(ctx context.Context, s *State, priv *ecdh.PrivateKey, c *fcmConfig) error {
	if c == nil {
		log.Warn("FCM registration skipped: configuration is incomplete", "endpoint_exists", s.Endpoint != "")
		return fc.ensureSite(ctx, s)
	}
	if s.Endpoint == "" {
		log.Debug("FCM registration skipped: push endpoint is not available yet")
		return nil
	}
	hash := registrationHash(c, s, priv.PublicKey().Bytes())
	if s.FCMToken == "" || s.FCMConfigHash != hash || time.Since(s.FCMUpdatedAt) >= registrationMaxAge {
		rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		log.Debug("registering FCM token")
		err := fc.registerFCM(rctx, c, s, priv.PublicKey().Bytes())
		cancel()
		if err != nil {
			return fmt.Errorf("register FCM token: %w", err)
		}
		log.Info("FCM registration refreshed")
	}
	log.Debug("checking TwitCasting FCM registration", "site_token_matches", s.SiteToken == s.FCMToken, "cookie_set", os.Getenv("TC_COOKIE") != "")
	if err := fc.ensureSite(ctx, s); err != nil {
		return err
	}
	return nil
}

// 對應網站前端的 POST /push/register/fcm（需登入 Cookie）。
// TC_COOKIE：完整 Cookie header 字串（含登入 session 與 web_devid）。
// TC_CSRF_TOKEN：網站請求中的 X-CSRF-TOKEN。
// TC_DEVICE_ID：未設定時改用 Cookie 內的 web_devid（請確認兩者是否相同）。
func (fc FCMClient) ensureSite(ctx context.Context, s *State) error {
	cookie := os.Getenv("TC_COOKIE")
	if cookie == "" || s.FCMToken == "" {
		return nil
	}
	if err := client.ValidateLoginCookie(cookie); err != nil {
		return fmt.Errorf("site registration: %w", err)
	}
	dev := os.Getenv("TC_DEVICE_ID")
	if dev == "" {
		dev = client.CookieValue(cookie, "web_devid")
	}
	if dev == "" {
		log.Warn("site registration skipped: device ID is missing")
		return fmt.Errorf("site registration: TC_DEVICE_ID is unset and web_devid is missing from TC_COOKIE")
	}
	account := client.CookieValue(cookie, "tc_id")
	if s.SiteToken == s.FCMToken && s.SiteAccount == account && s.SiteDevice == dev {
		return nil
	}
	rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	hdr := http.Header{
		"Cookie":  {cookie},
		"Origin":  {"https://twitcasting.tv"},
		"Referer": {"https://twitcasting.tv/"},
	}
	token, err := fc.siteCSRFToken(rctx, cookie)
	if err != nil {
		return fmt.Errorf("site registration: %w", err)
	}
	hdr.Set("X-CSRF-TOKEN", token)
	in := map[string]string{"device_id": dev, "token": s.FCMToken}
	baseURL := fc.siteBaseURL
	if baseURL == "" {
		baseURL = defaultSiteBaseURL
	}
	var response map[string]json.RawMessage
	if err := fc.doJSON(rctx, baseURL+"/push/register/fcm", hdr, in, &response); err != nil {
		return fmt.Errorf("site registration: %w", err) // 401/403 多半是登入 Cookie 過期
	}
	if response == nil || len(response) != 0 {
		return fmt.Errorf("site registration: unexpected response; binding is unconfirmed")
	}
	previousToken, previousAccount, previousDevice := s.SiteToken, s.SiteAccount, s.SiteDevice
	s.SiteToken, s.SiteAccount, s.SiteDevice = s.FCMToken, account, dev
	if err := s.save(); err != nil {
		s.SiteToken, s.SiteAccount, s.SiteDevice = previousToken, previousAccount, previousDevice
		return fmt.Errorf("save state: %w", err)
	}
	log.Info("site registration completed")
	return nil
}
