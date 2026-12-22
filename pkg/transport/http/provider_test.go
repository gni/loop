package http

import "testing"

func TestHasAPIVersionSuffix(t *testing.T) {
	cases := []struct {
		in   string
		want bool
	}{
		{"/v1", true},
		{"/v2", true},
		{"/v2/", true},
		{"/api/paas/v4", true},
		{"/v1beta", true},
		{"/v2alpha", true},
		{"/v2.0", true},
		{"/v2.1beta", true},
		{"/V2", true},
		{"/v10", true},
		{"https://example.com/v2", true},
		{"https://example.com/api/v2/", true},
		{"https://v2", false},
		{"/api", false},
		{"/srv1", false},
		{"/v2extra", false},
		{"/v2.", false},
		{"/v", false},
		{"/", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := HasAPIVersionSuffix(tc.in); got != tc.want {
			t.Errorf("HasAPIVersionSuffix(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestModelDiscoveryURL(t *testing.T) {
	cases := []struct {
		endpoint string
		api      string
		want     string
	}{
		{"https://example.com", "chat-completions", "https://example.com/v1/models"},
		{"https://example.com/api", "chat-completions", "https://example.com/api/v1/models"},
		{"https://example.com/v1", "chat-completions", "https://example.com/v1/models"},
		{"https://example.com/v2", "chat-completions", "https://example.com/v2/models"},
		{"https://example.com/v2/", "chat-completions", "https://example.com/v2/models"},
		{"https://example.com/v2/chat/completions", "chat-completions", "https://example.com/v2/models"},
		{"https://example.com/v2/responses", "responses", "https://example.com/v2/models"},
		{"https://example.com/v2/messages", "messages", "https://example.com/v2/models"},
		{"https://example.com/v2/models", "chat-completions", "https://example.com/v2/models"},
		{"https://open.bigmodel.cn/api/paas/v4", "chat-completions", "https://open.bigmodel.cn/api/paas/v4/models"},
		{"https://example.com", "generate-content", "https://example.com/v1beta/models"},
		{"https://example.com/v1beta", "generate-content", "https://example.com/v1beta/models"},
		{"https://example.com/v2", "generate-content", "https://example.com/v2/models"},
	}
	for _, tc := range cases {
		got, err := ModelDiscoveryURL(tc.endpoint, tc.api)
		if err != nil {
			t.Errorf("ModelDiscoveryURL(%q, %q) unexpected error: %v", tc.endpoint, tc.api, err)
			continue
		}
		if got != tc.want {
			t.Errorf("ModelDiscoveryURL(%q, %q) = %q, want %q", tc.endpoint, tc.api, got, tc.want)
		}
	}
}
