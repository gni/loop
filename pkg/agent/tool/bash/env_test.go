package bash

import (
	"strings"
	"testing"
)

func TestNewCommandStripsSecretEnvAndCaptureSkipsSecrets(t *testing.T) {
	secrets := map[string]string{
		"OPENAI_API_KEY":      "sk-test-secret",
		"LOOP_API_KEY":        "loop-secret",
		"LOOP_PQC_PASSPHRASE": "correct horse battery staple",
		"LD_PRELOAD":          "/tmp/evil.so",
		"BASH_ENV":            "/tmp/evil.sh",
		"NODE_OPTIONS":        "--require /tmp/evil.js",
		"PYTHONPATH":          "/tmp/evilpy",
		"GOFLAGS":             "-mod=vendor",
	}
	for k, v := range secrets {
		t.Setenv(k, v)
	}
	t.Setenv("MY_SAFE_TOOL_VAR", "ok")

	cmd := NewCommand("true")
	env := envSliceToMap(cmd.Env)
	for k := range secrets {
		if _, leaked := env[k]; leaked {
			t.Fatalf("NewCommand leaked %s into child env", k)
		}
	}

	ephemeral := []string{
		"LD_PRELOAD", "LD_LIBRARY_PATH", "DYLD_INSERT_LIBRARIES",
		"BASH_ENV", "ENV", "PROMPT_COMMAND", "IFS", "CDPATH",
		"GIT_SSH_COMMAND", "GIT_EXEC_PATH", "NODE_OPTIONS",
		"PYTHONPATH", "GOFLAGS", "OPENAI_API_KEY", "LOOP_PQC_PASSPHRASE",
		"CUSTOM_TOKEN", "SERVICE_SECRET",
	}
	for _, k := range ephemeral {
		t.Run("ephemeral_"+k, func(t *testing.T) {
			if !isEphemeralShellVar(k) {
				t.Fatalf("isEphemeralShellVar(%q) = false, want true", k)
			}
		})
	}
	if isEphemeralShellVar("MY_SAFE_TOOL_VAR") {
		t.Fatalf("ordinary user var marked ephemeral")
	}

	wrapped, capture, err := captureShellState("true")
	if err != nil {
		t.Fatalf("captureShellState failed: %v", err)
	}
	defer capture.Close()
	if !strings.Contains(wrapped, "OPENAI_*") || !strings.Contains(wrapped, "*_PASSPHRASE") || !strings.Contains(wrapped, "BASH_ENV") && !strings.Contains(wrapped, "BASH_*") {
		t.Fatalf("capture trap missing secret filter patterns:\n%s", wrapped)
	}
}
