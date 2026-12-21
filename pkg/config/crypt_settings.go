package config

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/gni/loop/pkg/crypt"
	"slices"
)

// CryptConfig groups post-quantum encryption, hybrid signing, and TLS PQC settings.
type CryptConfig struct {
	Enabled         bool   `json:"enabled"`
	Suite           string `json:"suite,omitempty"`
	StrictTLS       bool   `json:"strict_tls"`
	EncryptSessions bool   `json:"encrypt_sessions"`
}

// DefaultCryptConfig returns the safe defaults for the crypt config section.
func DefaultCryptConfig() CryptConfig {
	return CryptConfig{
		Enabled:         false,
		Suite:           string(crypt.SuiteStandard),
		StrictTLS:       false,
		EncryptSessions: true,
	}
}

// CryptSettingSpec describes one editable key under Config.Crypt.
type CryptSettingSpec struct {
	Key         string
	Field       string
	Name        string
	Description string
	Kind        string // "bool" or "option"
	Options     []string
}

var cryptSpecEntries = []CryptSettingSpec{
	{
		Key:         "crypt.enabled",
		Field:       "enabled",
		Name:        "PQC mode enabled",
		Description: "Enable post-quantum hybrid encryption, vault sealing, and PQC TLS 1.3 by default (same as --pqc)",
		Kind:        "bool",
	},
	{
		Key:         "crypt.suite",
		Field:       "suite",
		Name:        "PQC ciphersuite",
		Description: "Hybrid KEM + FIPS 204 signature suite (standard: MLKEM768-X25519 + ML-DSA-65/Ed25519; high: MLKEM1024-P384 + ML-DSA-87/Ed25519)",
		Kind:        "option",
		Options:     []string{string(crypt.SuiteStandard), string(crypt.SuiteHigh)},
	},
	{
		Key:         "crypt.strict_tls",
		Field:       "strict_tls",
		Name:        "strict PQC TLS 1.3",
		Description: "Reject non-loopback HTTPS endpoints that fall back from hybrid ML-KEM TLS 1.3 to classical key exchange",
		Kind:        "bool",
	},
	{
		Key:         "crypt.encrypt_sessions",
		Field:       "encrypt_sessions",
		Name:        "encrypt session records",
		Description: "Seal saved session messages with hybrid PQC envelopes while the vault is unlocked",
		Kind:        "bool",
	},
}

// CryptSettingSpecs returns all editable crypt.* settings in display order.
func CryptSettingSpecs() []CryptSettingSpec {
	out := make([]CryptSettingSpec, len(cryptSpecEntries))
	copy(out, cryptSpecEntries)
	return out
}

// CryptSettingKeys returns sorted dotted crypt.* keys.
func CryptSettingKeys() []string {
	keys := make([]string, len(cryptSpecEntries))
	for i, s := range cryptSpecEntries {
		keys[i] = s.Key
	}
	slices.Sort(keys)
	return keys
}

// FormatCryptSummary summarizes the crypt section for /config show and TUI menus.
func FormatCryptSummary(c CryptConfig) string {
	suite, err := crypt.ParseSuite(c.Suite)
	if err != nil {
		suite = crypt.SuiteStandard
	}
	shortSuite := "mlkem768+mldsa65"
	if suite == crypt.SuiteHigh {
		shortSuite = "mlkem1024+mldsa87"
	}
	if !c.Enabled {
		return "off (" + shortSuite + ")"
	}
	flags := []string{"on", shortSuite}
	if c.StrictTLS {
		flags = append(flags, "strict-tls")
	}
	return strings.Join(flags, ", ")
}

func (c *CryptConfig) normalize() {
	if c == nil {
		return
	}
	if strings.TrimSpace(c.Suite) == "" {
		c.Suite = string(crypt.SuiteStandard)
	} else if parsed, err := crypt.ParseSuite(c.Suite); err == nil {
		c.Suite = string(parsed)
	}
}

func (c *CryptConfig) validate() error {
	if c == nil {
		return nil
	}
	if strings.TrimSpace(c.Suite) != "" {
		if _, err := crypt.ParseSuite(c.Suite); err != nil {
			return fmt.Errorf("crypt.suite: %w", err)
		}
	}
	return nil
}

// CryptSettingValue returns the display value for a dotted crypt.* setting key.
func (cfg *Config) CryptSettingValue(key string) (string, error) {
	if cfg == nil {
		return "", fmt.Errorf("config is nil")
	}
	norm := strings.ToLower(strings.TrimSpace(key))
	norm = strings.TrimPrefix(norm, "crypt.")
	switch norm {
	case "enabled":
		return strconv.FormatBool(cfg.Crypt.Enabled), nil
	case "suite":
		if strings.TrimSpace(cfg.Crypt.Suite) == "" {
			return string(crypt.SuiteStandard), nil
		}
		return cfg.Crypt.Suite, nil
	case "strict_tls":
		return strconv.FormatBool(cfg.Crypt.StrictTLS), nil
	case "encrypt_sessions":
		return strconv.FormatBool(cfg.Crypt.EncryptSessions), nil
	default:
		return "", fmt.Errorf("unknown crypt setting: %s", key)
	}
}

// SetCryptValue validates and updates one crypt.* setting on cfg.
func (cfg *Config) SetCryptValue(key, raw string) error {
	if cfg == nil {
		return fmt.Errorf("config is nil")
	}
	norm := strings.ToLower(strings.TrimSpace(key))
	norm = strings.TrimPrefix(norm, "crypt.")
	switch norm {
	case "enabled":
		v, err := ParseBoolValue(raw)
		if err != nil {
			return err
		}
		cfg.Crypt.Enabled = v
	case "suite":
		suite, err := crypt.ParseSuite(raw)
		if err != nil {
			return err
		}
		cfg.Crypt.Suite = string(suite)
	case "strict_tls":
		v, err := ParseBoolValue(raw)
		if err != nil {
			return err
		}
		cfg.Crypt.StrictTLS = v
	case "encrypt_sessions":
		v, err := ParseBoolValue(raw)
		if err != nil {
			return err
		}
		cfg.Crypt.EncryptSessions = v
	default:
		return fmt.Errorf("unknown crypt setting: %s", key)
	}
	cfg.Crypt.normalize()
	return nil
}
