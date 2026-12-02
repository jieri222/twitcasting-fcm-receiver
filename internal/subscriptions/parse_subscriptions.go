package subscriptions

import (
	"context"
	"fmt"
	"html"
	"io"
	"regexp"
	"strings"
)

func (tc Client) loadPage(ctx context.Context) ([]byte, error) {
	url := tc.webBaseURL + "/notifyindex.php"
	// notifyindex.php is account-specific. Send the same session cookie used by
	// the subscribe API, otherwise TwitCasting serves the empty/no-user page.
	resp, err := tc.httpClient.Get(ctx, url, tc.headers)
	if err != nil {
		return nil, fmt.Errorf("failed to get notifyindex.php from twitcasting.tv: %w", err)
	}

	defer resp.Body.Close()
	if resp.Request != nil && resp.Request.URL.Path != "/notifyindex.php" {
		return nil, fmt.Errorf("subscription page redirected; check TC_COOKIE")
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, (4<<20)+1))
	if err != nil {
		return nil, fmt.Errorf("read subscription page: %w", err)
	}
	if len(body) > 4<<20 {
		return nil, fmt.Errorf("subscription page exceeds 4 MiB")
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("failed to get notifyindex.php with status=%d", resp.StatusCode)
	}

	return body, nil
}

var userSpans = regexp.MustCompile(`(?is)<span\b([^>]*)>(.*?)</span>`)
var classAttribute = regexp.MustCompile(`(?i)(?:^|\s)class\s*=\s*["']([^"']*)["']`)
var htmlTags = regexp.MustCompile(`<[^>]*>`)

func parseUsers(pageData []byte) []string {
	var users []string
	seen := make(map[string]bool)
	for _, match := range userSpans.FindAllSubmatch(pageData, -1) {
		class := classAttribute.FindSubmatch(match[1])
		if len(class) == 0 {
			continue
		}
		for _, name := range strings.Fields(string(class[1])) {
			if name != "tw-user-name-screen-name" {
				continue
			}
			user := strings.TrimSpace(html.UnescapeString(htmlTags.ReplaceAllString(string(match[2]), "")))
			if user != "" && !seen[user] {
				users = append(users, user)
				seen[user] = true
			}
			break
		}
	}
	return users
}

func subscriptionUsers(pageData []byte) ([]string, error) {
	users := parseUsers(pageData)
	if len(users) == 0 {
		// Without an authenticated empty-page fixture, absence of matches cannot
		// distinguish zero subscriptions from an expired session or changed markup.
		return nil, fmt.Errorf("no subscription entries found: check login, page format, or whether the list is empty")
	}
	return users, nil
}
