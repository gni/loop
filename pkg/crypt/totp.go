package crypt

import (
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"hash"
	"math"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultTOTPDigits is the standard 6-digit RFC 6238 OTP length.
	DefaultTOTPDigits = 6
	// DefaultTOTPPeriod is the standard 30-second RFC 6238 step window.
	DefaultTOTPPeriod = 30
	// DefaultTOTPSecretBytes uses a 256-bit (32-byte) secret for PQ-grade key entropy.
	DefaultTOTPSecretBytes = 32
	// DefaultRecoveryCodeCount is the number of one-time recovery codes generated on enrollment.
	DefaultRecoveryCodeCount = 8
)

var (
	base32NoPad      = base32.StdEncoding.WithPadding(base32.NoPadding)
	recoveryAlphabet = "23456789ABCDEFGHJKLMNPQRSTUVWXYZ" // 32 unambiguous symbols (5 bits each)
)

// GenerateTOTPSecret generates a 256-bit random secret and its Base32 encoding.
func GenerateTOTPSecret() (raw []byte, b32 string, err error) {
	raw, err = RandomBytes(DefaultTOTPSecretBytes)
	if err != nil {
		return nil, "", err
	}
	return raw, base32NoPad.EncodeToString(raw), nil
}

// DecodeTOTPSecret decodes a user-formatted Base32 secret (ignoring spaces/hyphens/case).
func DecodeTOTPSecret(b32 string) ([]byte, error) {
	cleaned := strings.ToUpper(strings.TrimSpace(b32))
	cleaned = strings.ReplaceAll(cleaned, " ", "")
	cleaned = strings.ReplaceAll(cleaned, "-", "")
	cleaned = strings.TrimRight(cleaned, "=")
	if cleaned == "" {
		return nil, fmt.Errorf("empty TOTP secret")
	}
	raw, err := base32NoPad.DecodeString(cleaned)
	if err != nil {
		return nil, fmt.Errorf("invalid Base32 TOTP secret: %w", err)
	}
	if len(raw) < 16 {
		return nil, fmt.Errorf("TOTP secret must be at least 128 bits")
	}
	return raw, nil
}

// BuildOTPAuthURI builds a standard otpauth://totp URI scannable by authenticator apps.
func BuildOTPAuthURI(issuer, account, secretBase32 string, algo TOTPAlgorithm, digits, period int) string {
	issuer = strings.TrimSpace(issuer)
	if issuer == "" {
		issuer = "loop"
	}
	account = strings.TrimSpace(account)
	if account == "" {
		account = "vault"
	}
	if algo == "" {
		algo = TOTPAlgoSHA1
	}
	if digits <= 0 {
		digits = DefaultTOTPDigits
	}
	if period <= 0 {
		period = DefaultTOTPPeriod
	}
	label := url.PathEscape(issuer) + ":" + url.PathEscape(account)
	q := url.Values{}
	q.Set("secret", strings.ToUpper(strings.TrimRight(strings.TrimSpace(secretBase32), "=")))
	q.Set("issuer", issuer)
	q.Set("algorithm", string(algo))
	q.Set("digits", strconv.Itoa(digits))
	q.Set("period", strconv.Itoa(period))
	return "otpauth://totp/" + label + "?" + q.Encode()
}

func totpHashFunc(algo TOTPAlgorithm) (func() hash.Hash, error) {
	switch algo {
	case "", TOTPAlgoSHA1:
		return sha1.New, nil
	case TOTPAlgoSHA256:
		return sha256.New, nil
	case TOTPAlgoSHA512:
		return sha512.New, nil
	default:
		return nil, fmt.Errorf("unsupported TOTP algorithm %q", algo)
	}
}

// ComputeTOTPAt computes the RFC 6238 TOTP code for a specific Unix step counter.
func ComputeTOTPAt(secret []byte, step int64, algo TOTPAlgorithm, digits int) (string, error) {
	if len(secret) == 0 {
		return "", fmt.Errorf("TOTP secret is empty")
	}
	if digits < 6 || digits > 8 {
		digits = DefaultTOTPDigits
	}
	hashFn, err := totpHashFunc(algo)
	if err != nil {
		return "", err
	}
	var counter [8]byte
	binary.BigEndian.PutUint64(counter[:], uint64(step))

	mac := hmac.New(hashFn, secret)
	_, _ = mac.Write(counter[:])
	sum := mac.Sum(nil)
	if len(sum) < 20 {
		return "", fmt.Errorf("unexpected HMAC output size")
	}

	offset := sum[len(sum)-1] & 0x0f
	binCode := (uint32(sum[offset]&0x7f) << 24) |
		(uint32(sum[offset+1]) << 16) |
		(uint32(sum[offset+2]) << 8) |
		uint32(sum[offset+3])

	mod := uint32(math.Pow10(digits))
	otp := binCode % mod
	return fmt.Sprintf("%0*d", digits, otp), nil
}

// ComputeTOTP computes the current RFC 6238 code at timestamp now.
func ComputeTOTP(secret []byte, now time.Time, algo TOTPAlgorithm, digits, period int) (string, int64, error) {
	if period <= 0 {
		period = DefaultTOTPPeriod
	}
	step := now.Unix() / int64(period)
	code, err := ComputeTOTPAt(secret, step, algo, digits)
	return code, step, err
}

// VerifyTOTP checks code in constant time across [step-1, step, step+1] and
// rejects replays against lastAcceptedStep.
func VerifyTOTP(secret []byte, code string, now time.Time, algo TOTPAlgorithm, digits, period int, lastAcceptedStep int64) (acceptedStep int64, ok bool, err error) {
	if digits <= 0 {
		digits = DefaultTOTPDigits
	}
	if period <= 0 {
		period = DefaultTOTPPeriod
	}
	cleaned := strings.TrimSpace(code)
	cleaned = strings.ReplaceAll(cleaned, " ", "")
	cleaned = strings.ReplaceAll(cleaned, "-", "")
	if len(cleaned) != digits {
		return 0, false, nil
	}
	for i := 0; i < len(cleaned); i++ {
		if cleaned[i] < '0' || cleaned[i] > '9' {
			return 0, false, nil
		}
	}

	currentStep := now.Unix() / int64(period)
	matchedStep := int64(0)
	matched := false
	for delta := int64(-1); delta <= 1; delta++ {
		step := currentStep + delta
		if step < 0 {
			continue
		}
		candidate, calcErr := ComputeTOTPAt(secret, step, algo, digits)
		if calcErr != nil {
			return 0, false, calcErr
		}
		if subtle.ConstantTimeCompare([]byte(cleaned), []byte(candidate)) == 1 {
			matched = true
			matchedStep = step
		}
	}
	if !matched {
		return 0, false, nil
	}
	if lastAcceptedStep > 0 && matchedStep <= lastAcceptedStep {
		return 0, false, fmt.Errorf("TOTP code already used; wait for the next %ds window", period)
	}
	return matchedStep, true, nil
}

// GenerateRecoveryCodes creates high-entropy one-time recovery codes (80 bits each)
// and their salted SHA3-256 digests for safe storage.
func GenerateRecoveryCodes(count int) (plain []string, hashed []RecoveryHash, err error) {
	if count <= 0 {
		count = DefaultRecoveryCodeCount
	}
	plain = make([]string, 0, count)
	hashed = make([]RecoveryHash, 0, count)
	for range count {
		raw, rerr := RandomBytes(16)
		if rerr != nil {
			return nil, nil, rerr
		}
		var sb strings.Builder
		for i := range 16 {
			if i > 0 && i%4 == 0 {
				sb.WriteByte('-')
			}
			sb.WriteByte(recoveryAlphabet[int(raw[i])%len(recoveryAlphabet)])
		}
		code := sb.String()
		salt, serr := RandomBytes(16)
		if serr != nil {
			return nil, nil, serr
		}
		digest := hashRecoveryCode(salt, code)
		plain = append(plain, code)
		hashed = append(hashed, RecoveryHash{
			Salt: base64.StdEncoding.EncodeToString(salt),
			Hash: base64.StdEncoding.EncodeToString(digest[:]),
		})
	}
	return plain, hashed, nil
}

func normalizeRecoveryCode(code string) string {
	cleaned := strings.ToUpper(strings.TrimSpace(code))
	cleaned = strings.ReplaceAll(cleaned, "-", "")
	cleaned = strings.ReplaceAll(cleaned, " ", "")
	return cleaned
}

func hashRecoveryCode(salt []byte, code string) [32]byte {
	return SumSHA3256([]byte("loop-pqc-recovery-v1\x00"), salt, []byte{0}, []byte(normalizeRecoveryCode(code)))
}

// ConsumeRecoveryCode checks code against stored salted SHA3-256 hashes in constant time
// and returns the remaining slice with the matched entry removed.
func ConsumeRecoveryCode(hashes []RecoveryHash, code string) (remaining []RecoveryHash, matched bool) {
	if len(hashes) == 0 || len(normalizeRecoveryCode(code)) < 12 {
		return hashes, false
	}
	matchIdx := -1
	for i, item := range hashes {
		salt, err1 := base64.StdEncoding.DecodeString(item.Salt)
		want, err2 := base64.StdEncoding.DecodeString(item.Hash)
		if err1 != nil || err2 != nil || len(want) != 32 {
			continue
		}
		got := hashRecoveryCode(salt, code)
		if subtle.ConstantTimeCompare(got[:], want) == 1 && matchIdx == -1 {
			matchIdx = i
		}
	}
	if matchIdx < 0 {
		return hashes, false
	}
	remaining = make([]RecoveryHash, 0, len(hashes)-1)
	remaining = append(remaining, hashes[:matchIdx]...)
	remaining = append(remaining, hashes[matchIdx+1:]...)
	return remaining, true
}
