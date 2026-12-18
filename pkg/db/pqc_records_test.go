package db

import (
	"testing"

	"loop/pkg/domain/session"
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
