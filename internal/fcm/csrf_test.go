package fcm

import "testing"

func TestParseCSRFToken(t *testing.T) {
	for _, tt := range []struct{ name, page, want string }{
		{"escaped JSON", `<meta name="tc-page-variables" content="{&quot;csrf_token&quot;:&quot;a&amp;b&quot;}">`, "a&b"},
		{"attribute order", `<META content='{"csrf_token":"token"}' NAME='tc-page-variables'>`, "token"},
		{"missing meta", `<html>login</html>`, ""},
		{"missing token", `<meta name="tc-page-variables" content='{}'>`, ""},
		{"invalid JSON", `<meta name="tc-page-variables" content='invalid'>`, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseCSRFToken([]byte(tt.page))
			if got != tt.want || (err != nil) != (tt.want == "") {
				t.Fatalf("parseCSRFToken() = %q, %v", got, err)
			}
		})
	}
}
