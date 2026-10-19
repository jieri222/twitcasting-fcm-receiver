package fcm

import "testing"

func TestFCMConfigFromEnv(t *testing.T) {
	tests := []struct {
		name    string
		apiKey  string
		project string
		app     string
		vapid   string
		wantNil bool
	}{
		{name: "all required values", apiKey: "api-key", project: "project-id", app: "app-id", vapid: "vapid-key"},
		{name: "optional VAPID key omitted", apiKey: "api-key", project: "project-id", app: "app-id"},
		{name: "missing API key", project: "project-id", app: "app-id", wantNil: true},
		{name: "missing project ID", apiKey: "api-key", app: "app-id", wantNil: true},
		{name: "missing app ID", apiKey: "api-key", project: "project-id", wantNil: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("FCM_API_KEY", tt.apiKey)
			t.Setenv("FCM_PROJECT_ID", tt.project)
			t.Setenv("FCM_APP_ID", tt.app)
			t.Setenv("FCM_VAPID_KEY", tt.vapid)

			got := fcmConfigFromEnv()
			if tt.wantNil {
				if got != nil {
					t.Fatalf("fcmConfigFromEnv() = %#v, want nil", got)
				}
				return
			}
			if got == nil {
				t.Fatal("fcmConfigFromEnv() = nil, want config")
			}
			if got.APIKey != tt.apiKey || got.ProjectID != tt.project || got.AppID != tt.app || got.VAPIDKey != tt.vapid {
				t.Fatalf("fcmConfigFromEnv() = %#v, want required values and VAPID key %q", got, tt.vapid)
			}
		})
	}
}
