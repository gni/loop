package agent

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/db"
)

func TestSlice1SecurityDefaultsAndProtectedPaths(t *testing.T) {
	t.Run("default_config_fail_closed_and_unified_threshold", func(t *testing.T) {
		t.Setenv("OPENAI_API_KEY", "sk-test")
		t.Setenv("OPENAI_API_BASE", "")
		cfg := config.DefaultConfig()
		if cfg.ProjectResources {
			t.Fatalf("DefaultConfig().ProjectResources = true, want false")
		}
		if cfg.CompressionThreshold != CompressionThresholdRatio() {
			t.Fatalf("DefaultConfig().CompressionThreshold = %v, want %v", cfg.CompressionThreshold, CompressionThresholdRatio())
		}
		if strings.Contains(cfg.Endpoint, "openai-compatible.local") {
			t.Fatalf("DefaultConfig().Endpoint leaked bogus host: %q", cfg.Endpoint)
		}
		if strings.Contains(cfg.SkillsDir, "/workspace/agent/skills") {
			t.Fatalf("DefaultConfig().SkillsDir leaked container path: %q", cfg.SkillsDir)
		}
	})

	t.Run("load_memory_context_fails_closed_when_config_nil", func(t *testing.T) {
		a := testAgent(t)
		memPath := filepath.Join(a.WorkspaceRoot, "MEMORY.md")
		if err := os.WriteFile(memPath, []byte("untrusted secret memory"), 0600); err != nil {
			t.Fatal(err)
		}
		a.Config = nil
		if got := a.LoadMemoryContext(); strings.Contains(got, "untrusted secret memory") {
			t.Fatalf("LoadMemoryContext loaded workspace MEMORY.md with nil config: %s", got)
		}
	})

	t.Run("safe_path_rejects_pqc_vault_json", func(t *testing.T) {
		a := testAgent(t)
		vaultPath := filepath.Join(filepath.Dir(a.ConfigPath), "pqc.vault.json")
		if _, err := a.SafePath(vaultPath); err == nil {
			t.Fatalf("SafePath allowed %s", vaultPath)
		}
		wsVault := filepath.Join(a.WorkspaceRoot, ".loop", "pqc.vault.json")
		if _, err := a.SafePath(wsVault); err == nil {
			t.Fatalf("SafePath allowed %s", wsVault)
		}
	})
}

func TestApprovalScopeStrictlyReadOnly(t *testing.T) {
	cases := []struct {
		name    string
		cmd     string
		wantKey string
	}{
		{"ls_ok", "ls -la", "bash:ls"},
		{"git_status_ok", "git status -s", "bash:git status"},
		{"git_diff_ok", "git diff HEAD~1", "bash:git diff"},
		{"rg_ok", "rg foo pkg/", "bash:rg"},
		{"pytest_blocked", "pytest", ""},
		{"eslint_fix_blocked", "eslint --fix .", ""},
		{"prettier_write_blocked", "prettier --write .", ""},
		{"make_blocked", "make test", ""},
		{"git_diff_output_blocked", "git diff --output=/tmp/out", ""},
		{"git_config_prefix_blocked", "git -c core.pager=sh diff", ""},
		{"git_ext_diff_blocked", "git diff --ext-diff", ""},
		{"rg_pre_blocked", "rg --pre=sh foo", ""},
		{"tree_output_blocked", "tree -o /tmp/tree.txt", ""},
		{"pipe_blocked", "ls | cat", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotKey, _ := approvalScopeForCall(db.ToolCall{
				Function: db.ToolFunction{Name: "bash", Arguments: `{"command":"` + tc.cmd + `"}`},
			})
			if gotKey != tc.wantKey {
				t.Fatalf("approvalScopeForCall(%q) = %q, want %q", tc.cmd, gotKey, tc.wantKey)
			}
		})
	}
}

func TestConcurrentDebugLoggerAndToolSettingsRaceFree(t *testing.T) {
	a := testAgent(t)
	logA := filepath.Join(t.TempDir(), "a.log")
	logB := filepath.Join(t.TempDir(), "b.log")
	cfg := a.Config
	cfg.DebugLogFile = logA
	if err := a.ApplyConfig(cfg); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	wg.Add(4)
	go func() {
		defer wg.Done()
		for i := range 25 {
			id := a.BeginWireExchange(WireExchange{API: "chat", Method: "POST", URL: "http://example.invalid"})
			a.FinishWireExchange(id, 200, time.Millisecond, nil, "", nil)
			a.DebugLogToolExecution("s1", i, "read", "{}", "ok", nil, time.Millisecond)
		}
	}()
	go func() {
		defer wg.Done()
		for i := range 10 {
			next, err := a.Configuration()
			if err != nil {
				continue
			}
			if i%2 == 0 {
				next.DebugLogFile = logB
			} else {
				next.DebugLogFile = logA
			}
			_ = a.ApplyConfig(next)
		}
	}()
	go func() {
		defer wg.Done()
		for range 30 {
			a.DisableTools("grep")
			a.EnableTools("grep")
			a.EnableAllTools()
		}
	}()
	go func() {
		defer wg.Done()
		for range 50 {
			_ = a.IsToolDisabled("grep")
			_ = a.GetDisabledTools()
			_ = a.LoadMemoryContext()
			_ = a.GetDebugLogPath()
		}
	}()
	wg.Wait()
	if dl := a.debugLogger(); dl != nil {
		dl.Flush()
	}
}
