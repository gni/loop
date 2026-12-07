package config

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"loop/pkg/crypt"
)

// CryptConfig groups post-quantum encryption, hybrid signing, TLS PQC, and TOTP settings.
type CryptConfig struct {
	Enabled         bool   `json:"enabled"`
	Suite           string `json:"suite,omitempty"`
	StrictTLS       bool   `json:"strict_tls"`
	RequireTOTP     bool   `json:"require_totp"`
	TOTPAlgorithm   string `json:"totp_algorithm,omitempty"`
	EncryptSessions bool   `json:"encrypt_sessions"`
}

// DefaultCryptConfig returns the safe defaults for the crypt config section.
func DefaultCryptConfig() CryptConfig {
	return CryptConfig{
		Enabled:         false,
		Suite:           string(crypt.SuiteStandard),
		StrictTLS:       false,
		RequireTOTP:     true,
		TOTPAlgorithm:   string(crypt.TOTPAlgoSHA1),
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
		Key:         "crypt.require_totp",
		Field:       "require_totp",
		Name:        "require authenticator TOTP",
		Description: "Require a 6-digit RFC 6238 authenticator app code during PQC vault enrollment and unlock",
		Kind:        "bool",
	},
	{
		Key:         "crypt.totp_algorithm",
		Field:       "totp_algorithm",
		Name:        "TOTP digest algorithm",
		Description: "HMAC digest for authenticator app codes (SHA1 for universal app support, or SHA256/SHA512)",
		Kind:        "option",
		Options:     []string{string(crypt.TOTPAlgoSHA1), string(crypt.TOTPAlgoSHA256), string(crypt.TOTPAlgoSHA512)},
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
	sort.Strings(keys)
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
	if c.RequireTOTP {
		flags = append(flags, "totp")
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
	if strings.TrimSpace(c.TOTPAlgorithm) == "" {
		c.TOTPAlgorithm = string(crypt.TOTPAlgoSHA1)
	} else if parsed, err := crypt.ParseTOTPAlgorithm(c.TOTPAlgorithm); err == nil {
		c.TOTPAlgorithm = string(parsed)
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
	if strings.TrimSpace(c.TOTPAlgorithm) != "" {
		if _, err := crypt.ParseTOTPAlgorithm(c.TOTPAlgorithm); err != nil {
			return fmt.Errorf("crypt.totp_algorithm: %w", err)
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
	case "require_totp":
		return strconv.FormatBool(cfg.Crypt.RequireTOTP), nil
	case "totp_algorithm":
		if strings.TrimSpace(cfg.Crypt.TOTPAlgorithm) == "" {
			return string(crypt.TOTPAlgoSHA1), nil
		}
		return cfg.Crypt.TOTPAlgorithm, nil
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
	case "require_totp":
		v, err := ParseBoolValue(raw)
		if err != nil {
			return err
		}
		cfg.Crypt.RequireTOTP = v
	case "totp_algorithm":
		algo, err := crypt.ParseTOTPAlgorithm(raw)
		if err != nil {
			return err
		}
		cfg.Crypt.TOTPAlgorithm = string(algo)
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
