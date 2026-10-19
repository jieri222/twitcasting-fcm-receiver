package client

import (
	"strings"
	"testing"
)

func TestCookieValue(t *testing.T) {
	tests := []struct {
		name   string
		cookie string
		key    string
		want   string
	}{
		{name: "first cookie", cookie: "web_devid=device-123; tc_ss=session-456", key: "web_devid", want: "device-123"},
		{name: "later cookie with spaces", cookie: "other=value;  tc_ss=session-456 ; web_devid=device-123", key: "tc_ss", want: "session-456"},
		{name: "value may contain equals", cookie: "token=a=b=c; web_devid=device-123", key: "token", want: "a=b=c"},
		{name: "missing cookie", cookie: "other=value", key: "web_devid", want: ""},
		{name: "empty cookie", cookie: "", key: "web_devid", want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := CookieValue(tt.cookie, tt.key); got != tt.want {
				t.Fatalf("CookieValue(%q, %q) = %q, want %q", tt.cookie, tt.key, got, tt.want)
			}
		})
	}
}

func TestValidateLoginCookie(t *testing.T) {
	tests := []struct {
		name    string
		cookie  string
		wantErr string
	}{
		{name: "both login cookies", cookie: "tc_id=user-123; tc_ss=session-456"},
		{name: "missing tc_id", cookie: "tc_ss=session-456", wantErr: "tc_id"},
		{name: "missing tc_ss", cookie: "tc_id=user-123", wantErr: "tc_ss"},
		{name: "missing both", cookie: "", wantErr: "tc_id, tc_ss"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateLoginCookie(tt.cookie)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("ValidateLoginCookie() error = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("ValidateLoginCookie() error = %v, want to contain %q", err, tt.wantErr)
			}
		})
	}
}
