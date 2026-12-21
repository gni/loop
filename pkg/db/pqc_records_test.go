package db

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gni/loop/pkg/crypt"
	"github.com/gni/loop/pkg/domain/session"
)

func TestDecodeSessionRecordRejectsInvalidPQCEnvelope(t *testing.T) {
	cases := []struct {
		name string
		line string
	}{
		{name: "empty_object", line: `{"type":"message","pqc_envelope":{}}`},
		{name: "null", line: `{"type":"message","pqc_envelope":null}`},
		{name: "string", line: `{"type":"message","pqc_envelope":"bad"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var rec session.Record
			if err := decodeSessionRecord(t.TempDir(), []byte(tc.line), &rec); err == nil {
				t.Fatalf("expected error for invalid pqc_envelope %s, got nil", tc.line)
			}
		})
	}
}

func TestDecodeSessionRecordAllowsPQCEnvelopeTextInMessage(t *testing.T) {
	line := `{"type":"message","id":"m1","message":{"role":"user","content":"discussing \"pqc_envelope\": {} in prose"}}`
	var rec session.Record
	if err := decodeSessionRecord(t.TempDir(), []byte(line), &rec); err != nil {
		t.Fatalf("decodeSessionRecord failed on ordinary message mentioning pqc_envelope: %v", err)
	}
	if !strings.Contains(rec.Message.Content, `"pqc_envelope": {}`) {
		t.Fatalf("unexpected decoded content: %q", rec.Message.Content)
	}
}

func TestImportContextSealsRecordsWhenPQCEnabled(t *testing.T) {
	cfgDir := t.TempDir()
	sessionsDir := filepath.Join(cfgDir, "sessions")
	v, err := crypt.InitVault(cfgDir, crypt.InitOptions{
		Suite:          crypt.SuiteStandard,
		Passphrase:     "slice1-test-passphrase",
		Argon2Time:     crypt.MinArgon2Time,
		Argon2MemoryKB: crypt.MinArgon2MemoryKiB,
		Argon2Threads:  1,
	})
	if err != nil {
		t.Fatalf("InitVault: %v", err)
	}
	crypt.RegisterActiveVault(cfgDir, v)
	crypt.SetSessionEncryption(cfgDir, true)
	t.Cleanup(func() { crypt.UnregisterActiveVault(cfgDir) })

	store, err := NewJSONLStore(sessionsDir)
	if err != nil {
		t.Fatalf("NewJSONLStore: %v", err)
	}
	store.Workspace = t.TempDir()

	const secret = "UNIQUE_IMPORTED_SECRET_PAYLOAD_98765"
	payload := `{"type":"session","version":1,"id":"orig-1","cwd":"/tmp"}` + "\n" +
		`{"type":"message","id":"m1","message":{"role":"user","content":"` + secret + `"}}` + "\n"
	id, err := store.ImportContext(t.Context(), strings.NewReader(payload))
	if err != nil {
		t.Fatalf("ImportContext: %v", err)
	}

	raw, err := os.ReadFile(store.sessionPath(id))
	if err != nil {
		t.Fatalf("read imported session: %v", err)
	}
	if strings.Contains(string(raw), secret) {
		t.Fatalf("ImportContext wrote plaintext secret to disk while PQC session encryption was active:\n%s", raw)
	}
	if !strings.Contains(string(raw), `"pqc_envelope"`) {
		t.Fatalf("ImportContext missing pqc_envelope sealing on disk:\n%s", raw)
	}

	entries, err := store.EntriesContext(t.Context(), id)
	if err != nil {
		t.Fatalf("EntriesContext: %v", err)
	}
	found := false
	for _, entry := range entries {
		if entry.Type == "message" && entry.Message.Content == secret {
			found = true
		}
	}
	if !found {
		t.Fatalf("decrypted imported session missing expected message content")
	}
}
