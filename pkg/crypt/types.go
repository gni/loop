package crypt

import (
	"fmt"
	"strings"
	"time"
)

const (
	// EnvelopeFormat identifies hybrid PQC HPKE + hybrid Ed25519/ML-DSA signed payloads.
	EnvelopeFormat = "loop-pqc-v1"

	// SignatureFormat identifies standalone detached hybrid Ed25519/ML-DSA signatures.
	SignatureFormat = "loop-pqc-sig-v1"

	// VaultFormat identifies the Argon2id-wrapped, hybrid-signed PQC keystore.
	VaultFormat = "loop-pqc-vault-v1"

	// VaultFileName is the private keystore filename stored inside the loop config directory.
	VaultFileName = "pqc.vault.json"

	// MinPassphraseLength enforces baseline passphrase entropy for offline Argon2id resistance.
	MinPassphraseLength = 10

	// DefaultArgon2Time, DefaultArgon2MemoryKiB, and DefaultArgon2Threads follow RFC 9106
	// recommendations for interactive local vault unlocks (64 MiB, 3 passes, 4 lanes).
	DefaultArgon2Time      uint32 = 3
	DefaultArgon2MemoryKiB uint32 = 64 * 1024
	DefaultArgon2Threads   uint8  = 4

	// MinArgon2Time and MinArgon2MemoryKiB prevent KDF downgrade tampering on vault files.
	MinArgon2Time      uint32 = 1
	MinArgon2MemoryKiB uint32 = 16 * 1024
)

// Suite names a paired hybrid KEM + hybrid digital signature ciphersuite.
type Suite string

const (
	// SuiteStandard pairs RFC 9180 / draft-ietf-hpke-pq MLKEM768-X25519 (X-Wing) + AES-256-GCM
	// with hybrid NIST FIPS 204 ML-DSA-65 + Ed25519 digital signatures (NIST Level 3).
	SuiteStandard Suite = "mlkem768-x25519+mldsa65-ed25519"

	// SuiteHigh pairs MLKEM1024-P384 + AES-256-GCM with hybrid NIST FIPS 204
	// ML-DSA-87 + Ed25519 digital signatures (NIST Level 5 / CNSA 2.0 class).
	SuiteHigh Suite = "mlkem1024-p384+mldsa87-ed25519"
)

// ParseSuite normalizes suite names and friendly aliases.
func ParseSuite(raw string) (Suite, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "standard", "default", "xwing", "mlkem768", "mlkem768-x25519", string(SuiteStandard):
		return SuiteStandard, nil
	case "high", "max", "cnsa", "cnsa2", "mlkem1024", "mlkem1024-p384", string(SuiteHigh):
		return SuiteHigh, nil
	default:
		return "", fmt.Errorf("unsupported PQC suite %q (use %q or %q)", raw, SuiteStandard, SuiteHigh)
	}
}

// KDFParams records Argon2id parameters used to wrap vault private key seeds.
type KDFParams struct {
	Algorithm string `json:"algorithm"`
	Time      uint32 `json:"time"`
	MemoryKiB uint32 `json:"memory_kib"`
	Threads   uint8  `json:"threads"`
	Salt      string `json:"salt"`
}

// PublicBundle holds the serialized hybrid KEM and hybrid signature public keys.
type PublicBundle struct {
	Suite   Suite  `json:"suite"`
	KeyID   string `json:"key_id"`
	KEM     string `json:"kem"`
	Ed25519 string `json:"ed25519"`
	MLDSA   string `json:"mldsa"`
}

// WrappedKeys stores the AES-256-GCM wrapped private key material.
type WrappedKeys struct {
	Nonce      string `json:"nonce"`
	Ciphertext string `json:"ciphertext"`
}

// Envelope is a self-describing, domain-separated, Encrypt-then-Sign PQC payload.
type Envelope struct {
	Format     string `json:"format"`
	Suite      Suite  `json:"suite"`
	KeyID      string `json:"key_id"`
	Purpose    string `json:"purpose"`
	CreatedAt  string `json:"created_at"`
	Enc        string `json:"enc"`
	Ciphertext string `json:"ciphertext"`
	SigEd25519 string `json:"sig_ed25519"`
	SigMLDSA   string `json:"sig_mldsa"`
}

// SignatureBundle holds a detached hybrid Ed25519 + FIPS 204 ML-DSA signature.
type SignatureBundle struct {
	Format     string `json:"format"`
	Suite      Suite  `json:"suite"`
	KeyID      string `json:"key_id"`
	Context    string `json:"context"`
	DigestSHA3 string `json:"digest_sha3"`
	CreatedAt  string `json:"created_at"`
	SigEd25519 string `json:"sig_ed25519"`
	SigMLDSA   string `json:"sig_mldsa"`
}

// TOTPAlgorithm enumerates supported RFC 6238 HMAC digests.
type TOTPAlgorithm string

const (
	TOTPAlgoSHA1   TOTPAlgorithm = "SHA1"
	TOTPAlgoSHA256 TOTPAlgorithm = "SHA256"
	TOTPAlgoSHA512 TOTPAlgorithm = "SHA512"
)

// ParseTOTPAlgorithm normalizes an RFC 6238 digest algorithm name.
func ParseTOTPAlgorithm(raw string) (TOTPAlgorithm, error) {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "", "SHA1", "SHA-1":
		return TOTPAlgoSHA1, nil
	case "SHA256", "SHA-256":
		return TOTPAlgoSHA256, nil
	case "SHA512", "SHA-512":
		return TOTPAlgoSHA512, nil
	default:
		return "", fmt.Errorf("unsupported TOTP algorithm %q (use SHA1, SHA256, or SHA512)", raw)
	}
}

// RecoveryHash stores one salted SHA3-256 hashed one-time recovery code.
type RecoveryHash struct {
	Salt string `json:"salt"`
	Hash string `json:"hash"`
}

// TOTPState stores authenticator metadata, replay state, lockout state, and
// the PQC-sealed 256-bit TOTP secret inside the vault file.
type TOTPState struct {
	Enabled          bool           `json:"enabled"`
	Issuer           string         `json:"issuer,omitempty"`
	Account          string         `json:"account,omitempty"`
	Algorithm        TOTPAlgorithm  `json:"algorithm,omitempty"`
	Digits           int            `json:"digits,omitempty"`
	Period           int            `json:"period,omitempty"`
	SealedSecret     *Envelope      `json:"sealed_secret,omitempty"`
	LastAcceptedStep int64          `json:"last_accepted_step,omitempty"`
	FailedAttempts   int            `json:"failed_attempts,omitempty"`
	LockedUntil      string         `json:"locked_until,omitempty"`
	RecoveryHashes   []RecoveryHash `json:"recovery_hashes,omitempty"`
}

// VaultFile is the on-disk representation of pqc.vault.json.
type VaultFile struct {
	Format           string       `json:"format"`
	Suite            Suite        `json:"suite"`
	KeyID            string       `json:"key_id"`
	CreatedAt        string       `json:"created_at"`
	RotatedAt        string       `json:"rotated_at,omitempty"`
	KDF              KDFParams    `json:"kdf"`
	PublicKeys       PublicBundle `json:"public_keys"`
	WrappedKeys      WrappedKeys  `json:"wrapped_keys"`
	TOTP             TOTPState    `json:"totp"`
	ManifestSigEd    string       `json:"manifest_sig_ed25519"`
	ManifestSigMLDSA string       `json:"manifest_sig_mldsa"`
}

// TLSObservation records the real negotiated parameters of an outbound TLS handshake.
type TLSObservation struct {
	Host          string
	Version       string
	Curve         string
	CurveID       uint16
	IsPostQuantum bool
	CipherSuite   string
	PeerCertAlgo  string
	ObservedAt    time.Time
}

// InitOptions controls PQC vault initialization.
type InitOptions struct {
	Suite          Suite
	Passphrase     string
	EnableTOTP     bool
	TOTPIssuer     string
	TOTPAccount    string
	TOTPAlgorithm  TOTPAlgorithm
	Argon2Time     uint32
	Argon2MemoryKB uint32
	Argon2Threads  uint8
}

// EnrollmentResult returns one-time authenticator enrollment material shown once to the user.
type EnrollmentResult struct {
	VaultPath     string
	Suite         Suite
	KeyID         string
	TOTPEnabled   bool
	OTPAuthURI    string
	SecretBase32  string
	QRText        string
	RecoveryCodes []string
}

// VaultStatus summarizes a vault's cryptographic posture for status views.
type VaultStatus struct {
	Exists            bool
	VaultPath         string
	Suite             Suite
	KeyID             string
	ManifestVerified  bool
	Unlocked          bool
	TOTPEnabled       bool
	TOTPAlgorithm     TOTPAlgorithm
	RecoveryRemaining int
	KDFSummary        string
	CreatedAt         string
	RotatedAt         string
}
