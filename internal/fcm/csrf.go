package fcm

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
)

var metaTags = regexp.MustCompile(`(?is)<meta\b[^>]*>`)
var metaAttributes = regexp.MustCompile(`(?i)([a-z][a-z0-9_-]*)\s*=\s*(?:"([^"]*)"|'([^']*)')`)

func parseCSRFToken(page []byte) (string, error) {
	for _, tag := range metaTags.FindAll(page, -1) {
		attrs := make(map[string]string)
		for _, attr := range metaAttributes.FindAllSubmatch(tag, -1) {
			value := string(attr[2])
			if value == "" {
				value = string(attr[3])
			}
			attrs[strings.ToLower(string(attr[1]))] = html.UnescapeString(value)
		}
		if attrs["name"] != "tc-page-variables" {
			continue
		}
		var variables struct {
			Token string `json:"csrf_token"`
		}
		if err := json.Unmarshal([]byte(attrs["content"]), &variables); err != nil {
			return "", fmt.Errorf("invalid tc-page-variables JSON")
		}
		if variables.Token != "" {
			return variables.Token, nil
		}
	}
	return "", fmt.Errorf("csrf_token missing from notifyindex.php; check TC_COOKIE")
}

func (fc FCMClient) siteCSRFToken(ctx context.Context, cookie string) (string, error) {
	if token := os.Getenv("TC_CSRF_TOKEN"); token != "" {
		return token, nil
	}
	base := fc.webBaseURL
	if base == "" {
		base = "https://twitcasting.tv"
	}
	resp, err := fc.Client.Get(ctx, base+"/notifyindex.php", http.Header{"Cookie": {cookie}})
	if err != nil {
		return "", fmt.Errorf("get CSRF token: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("get CSRF token: HTTP %d", resp.StatusCode)
	}
	if resp.Request != nil && resp.Request.URL.Path != "/notifyindex.php" {
		return "", fmt.Errorf("CSRF page redirected; check TC_COOKIE")
	}
	page, err := io.ReadAll(io.LimitReader(resp.Body, (4<<20)+1))
	if err != nil {
		return "", fmt.Errorf("read CSRF page: %w", err)
	}
	if len(page) > 4<<20 {
		return "", fmt.Errorf("CSRF page exceeds 4 MiB")
	}
	return parseCSRFToken(page)
}
