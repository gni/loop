package config

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestRecoverConfigBundleAllowsPartialSidecarJournals(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files []configFileUpdate
	}{
		{
			name: "main_only",
			files: []configFileUpdate{
				{path: "config.json", existed: true, previous: []byte(`{"model":"orig"}`)},
			},
		},
		{
			name: "main_and_providers",
			files: []configFileUpdate{
				{path: "config.json", existed: true, previous: []byte(`{"model":"orig"}`)},
				{path: "providers.json", existed: true, previous: []byte(`{"default":{"endpoint":"http://localhost:8080/v1"}}`)},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for i := range tc.files {
				tc.files[i].path = filepath.Join(dir, tc.files[i].path)
				if err := os.WriteFile(tc.files[i].path, []byte(`{"corrupted":true}`), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := prepareConfigJournal(dir, tc.files); err != nil {
				t.Fatalf("prepareConfigJournal: %v", err)
			}
			if err := recoverConfigBundleLocked(dir); err != nil {
				t.Fatalf("recoverConfigBundleLocked failed for %s: %v", tc.name, err)
			}
			for _, f := range tc.files {
				got, err := os.ReadFile(f.path)
				if err != nil {
					t.Fatalf("read restored %s: %v", f.path, err)
				}
				if string(got) != string(f.previous) {
					t.Fatalf("restored %s = %q, want %q", f.path, got, f.previous)
				}
			}
			if _, err := os.Stat(filepath.Join(dir, configJournalName)); !os.IsNotExist(err) {
				t.Fatalf("expected recovery journal removed, err=%v", err)
			}
		})
	}
}

func TestSaveProjectConfigStripsLiteralSubagentAPIKeys(t *testing.T) {
	dir := t.TempDir()
	projPath := filepath.Join(dir, "project.json")
	base := DefaultConfig()
	cfg, err := Clone(base)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ProjectBase = base
	cfg.ProjectPath = projPath
	cfg.Subagents.Profiles = map[string]SubagentProfile{
		"literal": {Name: "literal", Endpoint: "https://example.com/v1", APIKey: "sk-secret-value"},
		"envref":  {Name: "envref", Endpoint: "https://example.com/v1", APIKey: "env:SUBAGENT_KEY"},
	}

	if err := saveProjectConfig(context.Background(), cfg); err != nil {
		t.Fatalf("saveProjectConfig: %v", err)
	}
	data, err := os.ReadFile(projPath)
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string]any
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	sub := saved["subagents"].(map[string]any)
	profiles := sub["profiles"].(map[string]any)
	if _, hasKey := profiles["literal"].(map[string]any)["api_key"]; hasKey {
		t.Fatalf("literal subagent api_key leaked into project config: %s", data)
	}
	if got := profiles["envref"].(map[string]any)["api_key"]; got != "env:SUBAGENT_KEY" {
		t.Fatalf("expected env: reference preserved, got %v", got)
	}
}
