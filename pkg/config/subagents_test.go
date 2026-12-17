package config

import (
	"path/filepath"
	"testing"
)

func TestSubagentsConfigSettingsAndPersistence(t *testing.T) {
	cfg := DefaultConfig()
	if !cfg.Subagents.Enabled {
		t.Fatalf("expected subagents enabled by default")
	}
	if cfg.Subagents.ExecutionMode != "sequential" {
		t.Fatalf("default execution_mode = %q, want sequential", cfg.Subagents.ExecutionMode)
	}
	if cfg.Subagents.MaxParallel != 4 {
		t.Fatalf("default max_parallel = %d, want 4", cfg.Subagents.MaxParallel)
	}

	if err := cfg.SetValue("subagent_mode", "parallel"); err != nil {
		t.Fatalf("set subagent_mode alias: %v", err)
	}
	if err := cfg.SetValue("subagents.max_parallel", "6"); err != nil {
		t.Fatalf("set max_parallel: %v", err)
	}
	if err := cfg.SetValue("subagents.default_max_tokens", "32000"); err != nil {
		t.Fatalf("set default_max_tokens: %v", err)
	}
	if err := cfg.SetValue("subagents.parallel_inference", "true"); err != nil {
		t.Fatalf("set parallel_inference: %v", err)
	}
	if got, err := cfg.SettingValue("subagents.execution_mode"); err != nil || got != "parallel" {
		t.Fatalf("SettingValue(subagents.execution_mode) = (%q, %v), want (parallel, nil)", got, err)
	}

	cfg.Subagents.Profiles["reviewer"] = SubagentProfile{
		Name:          "reviewer",
		TaskKind:      "review",
		ExecutionMode: "parallel",
		Skills:        []string{"go_audit"},
		MaxTokens:     12000,
		MaxSteps:      8,
		Endpoint:      "http://gpu2.local:8000/v1",
		APIKey:        "env:VLLM_GPU2_KEY",
		Model:         "Qwen/Qwen2.5-Coder-32B",
		SystemPrompt:  "Check security and concurrency.",
	}
	if err := cfg.ValidateSettings(); err != nil {
		t.Fatalf("ValidateSettings failed: %v", err)
	}

	bad := DefaultConfig()
	bad.Subagents.Profiles["broken"] = SubagentProfile{
		Name:     "broken",
		Endpoint: "ftp://invalid.example/v1",
	}
	if err := bad.ValidateSettings(); err == nil {
		t.Fatalf("expected invalid subagent endpoint scheme to fail validation")
	}

	path := filepath.Join(t.TempDir(), "config.json")
	if err := SaveConfigContext(t.Context(), path, cfg); err != nil {
		t.Fatalf("SaveConfigContext failed: %v", err)
	}
	loaded, err := LoadConfigContext(t.Context(), path)
	if err != nil {
		t.Fatalf("LoadConfigContext failed: %v", err)
	}
	if loaded.Subagents.ExecutionMode != "parallel" || loaded.Subagents.MaxParallel != 6 || !loaded.Subagents.ParallelInference {
		t.Fatalf("loaded subagent globals mismatch: %+v", loaded.Subagents)
	}
	prof, ok := loaded.Subagents.Profiles["reviewer"]
	if !ok {
		t.Fatalf("expected reviewer profile after reload")
	}
	if !prof.ReadOnly || prof.TaskKind != "review" || prof.MaxTokens != 12000 || len(prof.Skills) != 1 || prof.Skills[0] != "go_audit" || prof.Endpoint != "http://gpu2.local:8000/v1" || prof.APIKey != "env:VLLM_GPU2_KEY" {
		t.Fatalf("loaded reviewer profile mismatch: %+v", prof)
	}
}
