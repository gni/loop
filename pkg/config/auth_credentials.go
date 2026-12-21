package config

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/gni/loop/pkg/crypt"
	"github.com/gni/loop/pkg/storage"
)

const authStoreMaxBytes = 1 << 20

type storedAuthCredential struct {
	Type        string `json:"type"`
	Issuer      string `json:"issuer"`
	Key         string `json:"key,omitempty"`
	Environment string `json:"environment,omitempty"`
}

func readAuthEntriesLocked(ctx context.Context, authPath string) (map[string]json.RawMessage, bool, error) {
	data, err := storage.ReadFileContext(ctx, authPath, authStoreMaxBytes*4)
	if os.IsNotExist(err) {
		return make(map[string]json.RawMessage), false, nil
	}
	if err != nil {
		return nil, false, err
	}
	data, _, err = crypt.UnsealIfEnvelope(filepath.Dir(authPath), "file:auth.json", data)
	if err != nil {
		return nil, true, fmt.Errorf("read credentials: %w", err)
	}
	if len(data) > authStoreMaxBytes {
		return nil, true, fmt.Errorf("credential file exceeds 1 MiB")
	}
	var entries map[string]json.RawMessage
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, true, fmt.Errorf("read credentials: %w", err)
	}
	if entries == nil {
		return nil, true, fmt.Errorf("credential file must contain a JSON object")
	}
	return entries, true, nil
}

// hydrateProviderAuthKeys populates in-memory provider API keys from auth.json
// when providers.json omits literal secrets. Environment references ($VAR) and
// legacy plaintext keys in providers.json take precedence when present.
func hydrateProviderAuthKeys(ctx context.Context, dir string, providers map[string]ProviderConfig) error {
	if len(providers) == 0 {
		return nil
	}
	authPath := filepath.Join(dir, "auth.json")
	if _, err := os.Stat(authPath); os.IsNotExist(err) {
		return nil
	}
	release, err := storage.LockContext(ctx, authPath+".lock", false)
	if err != nil {
		return err
	}
	defer release()

	entries, exists, err := readAuthEntriesLocked(ctx, authPath)
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}
	for name, profile := range providers {
		if strings.TrimSpace(profile.APIKey) != "" {
			continue
		}
		raw, ok := entries[name]
		if !ok {
			continue
		}
		var cred storedAuthCredential
		if err := json.Unmarshal(raw, &cred); err != nil {
			continue
		}
		if cred.Type != "api_key" || cred.Environment != "" || strings.TrimSpace(cred.Key) == "" {
			continue
		}
		if cred.Issuer != "" && profile.Endpoint != "" && cred.Issuer != profile.Endpoint {
			continue
		}
		profile.APIKey = cred.Key
		providers[name] = profile
	}
	return nil
}

// syncProviderAuthFile persists literal provider API keys to auth.json (0600)
// instead of plaintext providers.json while preserving OAuth, MCP, and
// environment-variable credentials untouched.
func syncProviderAuthFile(ctx context.Context, dir string, providers map[string]ProviderConfig) error {
	if len(providers) == 0 {
		return nil
	}
	authPath := filepath.Join(dir, "auth.json")
	currentDigest := providerAuthDigest(providers)
	saved, hasSaved := lookupSidecarDigests(dir)
	hasLiteralKey := false
	for _, profile := range providers {
		key := strings.TrimSpace(profile.APIKey)
		if key == "" {
			continue
		}
		if _, isEnv := parseEnvVarKey(key); !isEnv {
			hasLiteralKey = true
			break
		}
	}
	// If provider literal API keys have not changed since this config dir was
	// loaded or last saved, skip touching auth.json so unrelated settings can
	// still save while the PQC vault is locked or auth.json is read-only.
	if hasSaved && saved.hasAuth && currentDigest == saved.auth {
		if !hasLiteralKey {
			return nil
		}
		if _, err := os.Stat(authPath); err == nil {
			return nil
		}
	}
	if !hasLiteralKey {
		if _, err := os.Stat(authPath); os.IsNotExist(err) {
			return nil
		}
	}

	// Never downgrade or fail unrelated saves on an already PQC-sealed auth.json
	// when the vault is locked.
	v := crypt.ActiveVault(dir)
	if v == nil || !v.Unlocked() {
		if existing, err := storage.ReadFileContext(ctx, authPath, authStoreMaxBytes*4); err == nil && crypt.IsSealedEnvelope(existing) {
			if !hasLiteralKey && !hasSaved {
				return nil
			}
			return fmt.Errorf("cannot update PQC-encrypted auth.json while vault is locked: %w", crypt.ErrVaultLocked)
		}
	}

	release, err := storage.LockContext(ctx, authPath+".lock", true)
	if err != nil {
		return fmt.Errorf("lock auth store: %w", err)
	}
	defer release()

	entries, existed, err := readAuthEntriesLocked(ctx, authPath)
	if err != nil {
		return err
	}

	changed := false
	for name, profile := range providers {
		key := strings.TrimSpace(profile.APIKey)
		_, isEnv := parseEnvVarKey(key)
		if key != "" && !isEnv {
			var existing storedAuthCredential
			same := false
			if raw, ok := entries[name]; ok && json.Unmarshal(raw, &existing) == nil {
				same = existing.Type == "api_key" && existing.Issuer == profile.Endpoint && existing.Key == key && existing.Environment == ""
			}
			if !same {
				encoded, err := json.Marshal(storedAuthCredential{
					Type:   "api_key",
					Issuer: profile.Endpoint,
					Key:    key,
				})
				if err != nil {
					return err
				}
				entries[name] = encoded
				changed = true
			}
			continue
		}
		// Key was cleared or switched to an env reference: remove any prior
		// literal api_key entry so auth.Store does not override it with a stale key.
		if raw, ok := entries[name]; ok {
			var existing storedAuthCredential
			if json.Unmarshal(raw, &existing) == nil && existing.Type == "api_key" && existing.Environment == "" {
				delete(entries, name)
				changed = true
			}
		}
	}

	if !changed {
		return nil
	}
	if !existed && len(entries) == 0 {
		return nil
	}
	data, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return err
	}
	if len(data) > authStoreMaxBytes {
		return fmt.Errorf("credential file exceeds 1 MiB")
	}
	data, _, err = crypt.SealIfActive(dir, "file:auth.json", data)
	if err != nil {
		return fmt.Errorf("seal credentials: %w", err)
	}
	return WritePrivateFile(authPath, data)
}
