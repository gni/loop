package config

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestOnlyPersistCustomSystemInstructions(t *testing.T) {
	cfg := DefaultConfig()
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte(`"system_instruction"`)) {
		t.Fatal("saving a new config would pin the built-in prompt")
	}
	custom := "Principal Software Architect\n" + strings.Repeat("Keep this custom instruction.\n", 200)
	cfg.SystemInstruction = custom
	cfg.applyDefaults()
	if cfg.SystemInstruction != custom {
		t.Fatal("custom role was mistaken for a previous default")
	}
}
