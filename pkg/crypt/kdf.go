package crypt

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha3"
	"crypto/sha512"
	"encoding/base64"
	"fmt"
	"io"

	"golang.org/x/crypto/argon2"
)

// ZeroBytes overwrites sensitive byte material in memory.
func ZeroBytes(b []byte) {
	clear(b)
}

// RandomBytes returns n cryptographically secure random bytes.
func RandomBytes(n int) ([]byte, error) {
	if n <= 0 {
		return nil, fmt.Errorf("random byte length must be positive")
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(rand.Reader, buf); err != nil {
		return nil, fmt.Errorf("read random entropy: %w", err)
	}
	return buf, nil
}

// ValidatePassphrase enforces baseline passphrase strength for vault protection.
func ValidatePassphrase(passphrase string) error {
	if len([]rune(passphrase)) < MinPassphraseLength {
		return fmt.Errorf("passphrase must be at least %d characters", MinPassphraseLength)
	}
	return nil
}

// NewKDFParams builds hardened Argon2id parameters with a fresh 256-bit salt.
func NewKDFParams(timeCost, memoryKiB uint32, threads uint8) (KDFParams, error) {
	if timeCost == 0 {
		timeCost = DefaultArgon2Time
	}
	if memoryKiB == 0 {
		memoryKiB = DefaultArgon2MemoryKiB
	}
	if threads == 0 {
		threads = DefaultArgon2Threads
	}
	if timeCost < MinArgon2Time {
		return KDFParams{}, fmt.Errorf("argon2id time cost must be at least %d", MinArgon2Time)
	}
	if memoryKiB < MinArgon2MemoryKiB {
		return KDFParams{}, fmt.Errorf("argon2id memory must be at least %d KiB", MinArgon2MemoryKiB)
	}
	salt, err := RandomBytes(32)
	if err != nil {
		return KDFParams{}, err
	}
	return KDFParams{
		Algorithm: "argon2id",
		Time:      timeCost,
		MemoryKiB: memoryKiB,
		Threads:   threads,
		Salt:      base64.StdEncoding.EncodeToString(salt),
	}, nil
}

// DeriveMasterKey derives a 256-bit master key from a passphrase using RFC 9106 Argon2id.
func DeriveMasterKey(passphrase []byte, params KDFParams) ([]byte, error) {
	if len(passphrase) == 0 {
		return nil, fmt.Errorf("passphrase is empty")
	}
	if params.Algorithm != "argon2id" {
		return nil, fmt.Errorf("unsupported KDF algorithm %q", params.Algorithm)
	}
	if params.Time < MinArgon2Time || params.MemoryKiB < MinArgon2MemoryKiB || params.Threads == 0 {
		return nil, fmt.Errorf("argon2id parameters below minimum security floor (time=%d memory_kib=%d threads=%d)",
			params.Time, params.MemoryKiB, params.Threads)
	}
	salt, err := base64.StdEncoding.DecodeString(params.Salt)
	if err != nil || len(salt) < 16 {
		return nil, fmt.Errorf("invalid argon2id salt")
	}
	return argon2.IDKey(passphrase, salt, params.Time, params.MemoryKiB, params.Threads, 32), nil
}

// DeriveSubkey derives a domain-separated key from secret keying material via HKDF-SHA512.
func DeriveSubkey(secret, salt []byte, info string, length int) ([]byte, error) {
	if len(secret) == 0 {
		return nil, fmt.Errorf("HKDF input keying material is empty")
	}
	if length <= 0 {
		return nil, fmt.Errorf("HKDF key length must be positive")
	}
	return hkdf.Key(sha512.New, secret, salt, info, length)
}

// SealAESGCM encrypts plaintext with AES-256-GCM using a fresh 96-bit random nonce and AAD.
func SealAESGCM(key, aad, plaintext []byte) (nonce []byte, ciphertext []byte, err error) {
	if len(key) != 32 {
		return nil, nil, fmt.Errorf("AES-256-GCM requires a 32-byte key")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, nil, err
	}
	nonce, err = RandomBytes(aead.NonceSize())
	if err != nil {
		return nil, nil, err
	}
	ciphertext = aead.Seal(nil, nonce, plaintext, aad)
	return nonce, ciphertext, nil
}

// OpenAESGCM authenticates AAD and decrypts AES-256-GCM ciphertext.
func OpenAESGCM(key, aad, nonce, ciphertext []byte) ([]byte, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("AES-256-GCM requires a 32-byte key")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if len(nonce) != aead.NonceSize() {
		return nil, fmt.Errorf("invalid AES-GCM nonce length")
	}
	plaintext, err := aead.Open(nil, nonce, ciphertext, aad)
	if err != nil {
		return nil, fmt.Errorf("decryption failed (wrong passphrase or corrupted data)")
	}
	return plaintext, nil
}

// SumSHA3256 computes a 256-bit SHA3 digest (NIST FIPS 202).
func SumSHA3256(parts ...[]byte) [32]byte {
	h := sha3.New256()
	for _, p := range parts {
		_, _ = h.Write(p)
	}
	var sum [32]byte
	h.Sum(sum[:0])
	return sum
}
