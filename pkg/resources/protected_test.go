package resources

import (
	"os"
	"path/filepath"
	"testing"
)

func TestProtectedRuntimePathRejectsVaultSidecarsAndDirs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	loopDir := filepath.Join(home, ".loop")
	cfgPath := filepath.Join(loopDir, "config.json")
	if err := os.MkdirAll(loopDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(loopDir, "LOOP.md"), []byte("rules"), 0600); err != nil {
		t.Fatal(err)
	}

	ws := t.TempDir()
	wsLoop := filepath.Join(ws, ".loop")
	if err := os.MkdirAll(wsLoop, 0700); err != nil {
		t.Fatal(err)
	}

	blocked := []struct {
		name string
		path string
	}{
		{"home_vault", filepath.Join(loopDir, "pqc.vault.json")},
		{"home_recovery_journal", filepath.Join(loopDir, ".config-recovery.json")},
		{"home_tmp_config", filepath.Join(loopDir, ".loop-config-12345")},
		{"home_sessions_dir", filepath.Join(loopDir, "sessions", "abc.jsonl")},
		{"home_agents_dir", filepath.Join(loopDir, "agents", "worker.json")},
		{"home_trust_dir", filepath.Join(loopDir, "trust", "ws.json")},
		{"home_recovery_dir", filepath.Join(loopDir, "recovery", "state.json")},
		{"home_lock_file", filepath.Join(loopDir, "config.json.lock")},
		{"ws_vault", filepath.Join(wsLoop, "pqc.vault.json")},
		{"ws_recovery_journal", filepath.Join(wsLoop, ".config-recovery.json")},
		{"ws_tmp_config", filepath.Join(wsLoop, ".loop-config-999")},
		{"ws_sessions_dir", filepath.Join(wsLoop, "sessions", "s1.jsonl")},
		{"ws_lock_file", filepath.Join(wsLoop, "state.lock")},
	}
	for _, tc := range blocked {
		t.Run(tc.name, func(t *testing.T) {
			if err := CheckProtectedRuntimePath(tc.path, cfgPath); err == nil {
				t.Fatalf("CheckProtectedRuntimePath(%q) returned nil, want error", tc.path)
			}
			if !isProtectedLoopPath(tc.path) {
				t.Fatalf("isProtectedLoopPath(%q) returned false, want true", tc.path)
			}
		})
	}

	t.Run("attachment_rejects_workspace_vault", func(t *testing.T) {
		vaultPath := filepath.Join(wsLoop, "pqc.vault.json")
		if err := os.WriteFile(vaultPath, []byte(`{"secret":true}`), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := safeAttachmentPath(".loop/pqc.vault.json", ws); err == nil {
			t.Fatalf("safeAttachmentPath allowed .loop/pqc.vault.json")
		}
	})

	t.Run("loop_md_allowed", func(t *testing.T) {
		loopMD := filepath.Join(loopDir, "LOOP.md")
		if err := CheckProtectedRuntimePath(loopMD, cfgPath); err != nil {
			t.Fatalf("LOOP.md rejected unexpectedly: %v", err)
		}
		if isProtectedLoopPath(loopMD) {
			t.Fatalf("isProtectedLoopPath rejected LOOP.md unexpectedly")
		}
	})
}
