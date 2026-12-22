package http

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
)

func ApplyProviderHeaders(header http.Header, values map[string]string) {
	for key, value := range values {
		header.Set(key, os.ExpandEnv(value))
	}
}

// Keep protocol-specific authentication identical across inference, discovery,
// and accounting. Callers retain control over custom-header precedence.
func ApplyProviderAuthHeaders(header http.Header, api, key string) {
	switch api {
	case "messages":
		if key != "" {
			header.Set("x-api-key", key)
		}
		header.Set("anthropic-version", "2023-06-01")
	case "generate-content":
		if key != "" {
			header.Set("x-goog-api-key", key)
		}
	default:
		if key != "" {
			header.Set("Authorization", "Bearer "+key)
		}
	}
}

// HasAPIVersionSuffix reports whether endpointOrPath ends its path with an API
// version segment such as /v1, /v2, /v4, /v1beta, /v1alpha, or /v2.0.
func HasAPIVersionSuffix(endpointOrPath string) bool {
	path := endpointOrPath
	if u, err := url.Parse(endpointOrPath); err == nil && u.Host != "" {
		path = u.Path
	}
	trimmed := strings.TrimRight(path, "/")
	slash := strings.LastIndexByte(trimmed, '/')
	if slash < 0 {
		return false
	}
	seg := strings.ToLower(trimmed[slash+1:])
	if len(seg) < 2 || seg[0] != 'v' {
		return false
	}
	i := 1
	if seg[i] < '0' || seg[i] > '9' {
		return false
	}
	for i < len(seg) && seg[i] >= '0' && seg[i] <= '9' {
		i++
	}
	if i < len(seg) && seg[i] == '.' {
		i++
		if i >= len(seg) || seg[i] < '0' || seg[i] > '9' {
			return false
		}
		for i < len(seg) && seg[i] >= '0' && seg[i] <= '9' {
			i++
		}
	}
	rest := seg[i:]
	return rest == "" || rest == "alpha" || rest == "beta"
}

// ModelDiscoveryURL accepts either a base API URL or a completion endpoint.
func ModelDiscoveryURL(endpoint, api string) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", fmt.Errorf("invalid provider endpoint")
	}
	path := strings.TrimRight(u.Path, "/")
	for _, suffix := range []string{"/chat/completions", "/responses", "/messages", "/models"} {
		if before, ok := strings.CutSuffix(path, suffix); ok {
			path = before
			break
		}
	}
	if !HasAPIVersionSuffix(path) {
		if api == "generate-content" {
			path += "/v1beta"
		} else {
			path += "/v1"
		}
	}
	u.Path = path + "/models"
	u.RawPath = ""
	u.Fragment = ""
	return u.String(), nil
}
