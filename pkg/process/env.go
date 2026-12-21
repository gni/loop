package process

import (
	"os"
	"slices"
	"strings"
)

var allowedChildEnvKeys = map[string]bool{
	"PATH":                   true,
	"HOME":                   true,
	"USER":                   true,
	"LOGNAME":                true,
	"SHELL":                  true,
	"PWD":                    true,
	"TMPDIR":                 true,
	"TEMP":                   true,
	"TMP":                    true,
	"TZ":                     true,
	"TERM":                   true,
	"COLORTERM":              true,
	"NO_COLOR":               true,
	"FORCE_COLOR":            true,
	"CLICOLOR":               true,
	"LANG":                   true,
	"LANGUAGE":               true,
	"XDG_CONFIG_HOME":        true,
	"XDG_CACHE_HOME":         true,
	"XDG_DATA_HOME":          true,
	"XDG_STATE_HOME":         true,
	"XDG_RUNTIME_DIR":        true,
	"SSL_CERT_FILE":          true,
	"SSL_CERT_DIR":           true,
	"REQUESTS_CA_BUNDLE":     true,
	"NODE_EXTRA_CA_CERTS":    true,
	"HTTP_PROXY":             true,
	"HTTPS_PROXY":            true,
	"ALL_PROXY":              true,
	"NO_PROXY":               true,
	"GOPATH":                 true,
	"GOMODCACHE":             true,
	"GOCACHE":                true,
	"GOROOT":                 true,
	"CARGO_HOME":             true,
	"RUSTUP_HOME":            true,
	"VIRTUAL_ENV":            true,
	"CONDA_PREFIX":           true,
	"NVM_DIR":                true,
	"FNM_DIR":                true,
	"VOLTA_HOME":             true,
	"NODE_PATH":              true,
	"SYSTEMROOT":             true,
	"WINDIR":                 true,
	"COMSPEC":                true,
	"PATHEXT":                true,
	"OS":                     true,
	"USERPROFILE":            true,
	"HOMEDRIVE":              true,
	"HOMEPATH":               true,
	"APPDATA":                true,
	"LOCALAPPDATA":           true,
	"PROGRAMDATA":            true,
	"PROGRAMFILES":           true,
	"PROGRAMFILES(X86)":      true,
	"COMMONPROGRAMFILES":     true,
	"NUMBER_OF_PROCESSORS":   true,
	"PROCESSOR_ARCHITECTURE": true,
}

func isAllowedChildEnvKey(key string) bool {
	upper := strings.ToUpper(strings.TrimSpace(key))
	if upper == "" {
		return false
	}
	if allowedChildEnvKeys[upper] {
		return true
	}
	return strings.HasPrefix(upper, "LC_")
}

// FilteredEnv constructs a minimal allowlisted environment from the host
// process so third-party child processes (MCP servers, plugins, hooks, package
// commands) do not inherit ambient host API keys or secrets. Explicit overrides
// in extra always win and are appended deterministically.
func FilteredEnv(extra map[string]string) []string {
	merged := make(map[string]string, 32+len(extra))
	canonicalKey := make(map[string]string, 32+len(extra))

	for _, entry := range os.Environ() {
		key, val, ok := strings.Cut(entry, "=")
		if !ok || !isAllowedChildEnvKey(key) {
			continue
		}
		upper := strings.ToUpper(key)
		canonicalKey[upper] = key
		merged[upper] = val
	}

	for key, val := range extra {
		if strings.TrimSpace(key) == "" {
			continue
		}
		upper := strings.ToUpper(key)
		canonicalKey[upper] = key
		merged[upper] = val
	}

	keys := make([]string, 0, len(merged))
	for upper := range merged {
		keys = append(keys, upper)
	}
	slices.Sort(keys)

	out := make([]string, 0, len(keys))
	for _, upper := range keys {
		out = append(out, canonicalKey[upper]+"="+merged[upper])
	}
	return out
}
