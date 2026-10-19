package subscriptions

import (
	"net/http"
	"strings"
	"testing"
)

func TestValidateSubscriptionRequest(t *testing.T) {
	tests := []struct {
		name     string
		cookie   string
		deviceID string
		userID   string
		wantErr  string
	}{
		{name: "valid login and device", cookie: "tc_id=user; tc_ss=session; web_devid=device", deviceID: "device", userID: "alice"},
		{name: "missing login cookies", cookie: "web_devid=device", deviceID: "device", userID: "alice", wantErr: "tc_id, tc_ss"},
		{name: "missing device cookie", cookie: "tc_id=user; tc_ss=session", userID: "alice", wantErr: "web_devid"},
		{name: "missing channel name", cookie: "tc_id=user; tc_ss=session; web_devid=device", deviceID: "device", wantErr: "channel user ID"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tc := Client{
				headers:  http.Header{"Cookie": {tt.cookie}},
				deviceID: tt.deviceID,
			}
			err := tc.validate(tt.userID)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("validate() error = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("validate() error = %v, want to contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestListSubscriptionsRequiresLoginCookie(t *testing.T) {
	tc := Client{headers: http.Header{"Cookie": {"web_devid=device"}}}
	err := tc.ListSubscriptions(t.Context())
	if err == nil || !strings.Contains(err.Error(), "tc_id, tc_ss") {
		t.Fatalf("ListSubscriptions() error = %v, want missing login cookie error", err)
	}
}
