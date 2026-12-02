package subscriptions

import (
	"reflect"
	"testing"
)

func TestParseUsers(t *testing.T) {
	tests := []struct {
		name string
		page string
		want []string
	}{
		{
			name: "multiple subscribed channels",
			page: `<span class="tw-user-name-screen-name">alice</span><span class="tw-user-name-screen-name">bob</span>`,
			want: []string{"alice", "bob"},
		},
		{
			name: "no subscribed channels",
			page: `<html><body>No subscriptions</body></html>`,
			want: nil,
		},
		{
			name: "multiline span content",
			page: "<span class=\"tw-user-name-screen-name\">\nalice\n</span>",
			want: []string{"alice"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := parseUsers([]byte(tt.page)); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("parseUsers() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestParseUsersHandlesAttributesAndEntities(t *testing.T) {
	page := `<span data-id="1" class='extra tw-user-name-screen-name other'> alice&amp;bob </span><span class="tw-user-name-screen-name">alice&amp;bob</span>`
	if got := parseUsers([]byte(page)); !reflect.DeepEqual(got, []string{"alice&bob"}) {
		t.Fatalf("users = %v", got)
	}
}

func TestSubscriptionUsersRejectsAmbiguousPages(t *testing.T) {
	for _, page := range []string{`<html>Login</html>`, `<html>No subscriptions</html>`, `<html>Changed markup</html>`} {
		if _, err := subscriptionUsers([]byte(page)); err == nil {
			t.Fatal("ambiguous page reported as empty list")
		}
	}
}
