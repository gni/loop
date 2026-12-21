package db

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"

	"github.com/gni/loop/pkg/crypt"
	"github.com/gni/loop/pkg/domain/session"
)

type sealedSessionMessageMeta struct {
	Role string `json:"role,omitempty"`
}

// sealedSessionLine preserves the minimal non-sensitive graph pointers required
// by HistoryReader.index() while encrypting the full session.Record payload with
// a hybrid PQC envelope (ML-KEM+ECDH HPKE + AES-256-GCM + Ed25519+ML-DSA).
type sealedSessionLine struct {
	Type         string                    `json:"type"`
	ID           string                    `json:"id,omitempty"`
	ParentID     string                    `json:"parentId,omitempty"`
	Timestamp    string                    `json:"timestamp,omitempty"`
	ResetHistory bool                      `json:"reset_history,omitempty"`
	Message      *sealedSessionMessageMeta `json:"message,omitempty"`
	Messages     []struct{}                `json:"messages,omitempty"`
	PQCEnvelope  *crypt.Envelope           `json:"pqc_envelope"`
}

func configDirForSessions(sessionsDir string) string {
	if sessionsDir == "" {
		return ""
	}
	return filepath.Dir(filepath.Clean(sessionsDir))
}

func writeSessionLine(sessionsDir string, w io.Writer, v any) error {
	rec, isRecord := v.(session.Record)
	cfgDir := configDirForSessions(sessionsDir)
	if isRecord && crypt.SessionEncryptionEnabled(cfgDir) && shouldSealSessionRecord(rec) {
		plain, err := json.Marshal(rec)
		if err != nil {
			return err
		}
		sealedJSON, sealed, err := crypt.SealIfActive(cfgDir, "session-record", plain)
		crypt.ZeroBytes(plain)
		if err != nil {
			return fmt.Errorf("seal session record: %w", err)
		}
		if sealed {
			var env crypt.Envelope
			if err := json.Unmarshal(sealedJSON, &env); err != nil {
				return fmt.Errorf("decode sealed session envelope: %w", err)
			}
			lineObj := sealedSessionLine{
				Type:         rec.Type,
				ID:           rec.ID,
				ParentID:     rec.ParentID,
				Timestamp:    rec.Timestamp,
				ResetHistory: rec.ResetHistory,
				PQCEnvelope:  &env,
			}
			if rec.Type == "" || rec.Type == "message" {
				lineObj.Message = &sealedSessionMessageMeta{Role: rec.Message.Role}
			} else if len(rec.Messages) > 0 {
				lineObj.Messages = []struct{}{{}}
			}
			return writeJSONLine(w, lineObj)
		}
	}
	return writeJSONLine(w, v)
}

func shouldSealSessionRecord(rec session.Record) bool {
	switch rec.Type {
	case "", "message", "context", "compaction":
		return true
	default:
		return false
	}
}

func decodeSessionRecord(sessionsDir string, line []byte, out *session.Record) error {
	if bytes.Contains(line, []byte(`"pqc_envelope"`)) {
		var envHeader struct {
			PQCEnvelope json.RawMessage `json:"pqc_envelope"`
		}
		if err := json.Unmarshal(line, &envHeader); err != nil {
			return fmt.Errorf("decode session record envelope: %w", err)
		}
		if len(envHeader.PQCEnvelope) > 0 {
			if !crypt.IsSealedEnvelope(envHeader.PQCEnvelope) {
				return fmt.Errorf("invalid or empty pqc_envelope in session record")
			}
			cfgDir := configDirForSessions(sessionsDir)
			plain, _, err := crypt.UnsealIfEnvelope(cfgDir, "session-record", envHeader.PQCEnvelope)
			if err != nil {
				return err
			}
			defer crypt.ZeroBytes(plain)
			return json.Unmarshal(plain, out)
		}
	}
	return json.Unmarshal(line, out)
}
