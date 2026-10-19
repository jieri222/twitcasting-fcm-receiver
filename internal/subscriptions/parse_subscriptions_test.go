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
			want: []string{"\nalice\n"},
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
