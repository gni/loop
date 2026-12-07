package crypt

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"loop/pkg/storage"
)

const (
	maxVaultBytes       = 1 << 20 // 1 MiB
	vaultWrapHKDFInfo   = "loop-pqc-v1:vault-key-wrap"
	maxFailedTOTPBefore = 5
)

// ErrVaultLocked indicates that an encrypted PQC payload cannot be opened until the vault is unlocked.
var ErrVaultLocked = errors.New("PQC vault is locked; unlock with --pqc")

// Vault manages a persistent hybrid PQC keystore, TOTP authenticator gate, and in-memory key lifecycle.
type Vault struct {
	mu               sync.Mutex
	dir              string
	path             string
	file             VaultFile
	manifestVerified bool
	identity         *Identity
	nowFn            func() time.Time
}

// VaultPath returns the canonical pqc.vault.json path inside configDir.
func VaultPath(configDir string) string {
	return filepath.Join(configDir, VaultFileName)
}

// VaultExists reports whether pqc.vault.json exists in configDir.
func VaultExists(configDir string) bool {
	if strings.TrimSpace(configDir) == "" {
		return false
	}
	_, err := os.Stat(VaultPath(configDir))
	return err == nil
}

func (v *Vault) now() time.Time {
	if v != nil && v.nowFn != nil {
		return v.nowFn()
	}
	return time.Now()
}

// SetClockForTesting overrides time source on a vault instance.
func (v *Vault) SetClock(fn func() time.Time) {
	v.mu.Lock()
	v.nowFn = fn
	v.mu.Unlock()
}

func vaultWrapAAD(vf *VaultFile) []byte {
	var b bytes.Buffer
	appendLenPrefixed(&b, []byte(vf.Format))
	appendLenPrefixed(&b, []byte(vf.Suite))
	appendLenPrefixed(&b, []byte(vf.KeyID))
	appendLenPrefixed(&b, []byte(vf.PublicKeys.KEM))
	appendLenPrefixed(&b, []byte(vf.PublicKeys.Ed25519))
	appendLenPrefixed(&b, []byte(vf.PublicKeys.MLDSA))
	return b.Bytes()
}

func vaultManifestTranscript(vf *VaultFile) ([]byte, error) {
	unsigned := *vf
	unsigned.ManifestSigEd = ""
	unsigned.ManifestSigMLDSA = ""
	raw, err := json.Marshal(unsigned)
	if err != nil {
		return nil, err
	}
	sum := SumSHA3256([]byte(manifestSigCtx+"\x00"), raw)
	return sum[:], nil
}

func signVaultManifest(id *Identity, vf *VaultFile) error {
	transcript, err := vaultManifestTranscript(vf)
	if err != nil {
		return err
	}
	sigEd, sigDSA, err := id.signHybrid(manifestSigCtx, transcript)
	if err != nil {
		return err
	}
	vf.ManifestSigEd = base64.StdEncoding.EncodeToString(sigEd)
	vf.ManifestSigMLDSA = base64.StdEncoding.EncodeToString(sigDSA)
	return nil
}

func verifyVaultManifest(vf *VaultFile) error {
	if vf.Format != VaultFormat {
		return fmt.Errorf("unsupported vault format %q", vf.Format)
	}
	sigEd, err := base64.StdEncoding.DecodeString(vf.ManifestSigEd)
	if err != nil {
		return fmt.Errorf("decode vault Ed25519 manifest signature: %w", err)
	}
	sigDSA, err := base64.StdEncoding.DecodeString(vf.ManifestSigMLDSA)
	if err != nil {
		return fmt.Errorf("decode vault ML-DSA manifest signature: %w", err)
	}
	transcript, err := vaultManifestTranscript(vf)
	if err != nil {
		return err
	}
	return verifyHybridWithBundle(vf.PublicKeys, manifestSigCtx, transcript, sigEd, sigDSA)
}

func wrapPrivateMaterial(id *Identity, passphrase string, kdf KDFParams, vf *VaultFile) (WrappedKeys, error) {
	passBytes := []byte(passphrase)
	master, err := DeriveMasterKey(passBytes, kdf)
	ZeroBytes(passBytes)
	if err != nil {
		return WrappedKeys{}, err
	}
	defer ZeroBytes(master)

	salt, err := base64.StdEncoding.DecodeString(kdf.Salt)
	if err != nil {
		return WrappedKeys{}, err
	}
	wrapKey, err := DeriveSubkey(master, salt, vaultWrapHKDFInfo+":"+vf.KeyID, 32)
	if err != nil {
		return WrappedKeys{}, err
	}
	defer ZeroBytes(wrapKey)

	mat := id.exportMaterial()
	defer func() {
		ZeroBytes(mat.KEMPrivate)
		ZeroBytes(mat.Ed25519Seed)
		ZeroBytes(mat.MLDSASeed)
	}()
	rawMat, err := json.Marshal(mat)
	if err != nil {
		return WrappedKeys{}, err
	}
	defer ZeroBytes(rawMat)

	nonce, ct, err := SealAESGCM(wrapKey, vaultWrapAAD(vf), rawMat)
	if err != nil {
		return WrappedKeys{}, err
	}
	return WrappedKeys{
		Nonce:      base64.StdEncoding.EncodeToString(nonce),
		Ciphertext: base64.StdEncoding.EncodeToString(ct),
	}, nil
}

func unwrapPrivateMaterial(passphrase string, vf *VaultFile) (*Identity, error) {
	passBytes := []byte(passphrase)
	master, err := DeriveMasterKey(passBytes, vf.KDF)
	ZeroBytes(passBytes)
	if err != nil {
		return nil, err
	}
	defer ZeroBytes(master)

	salt, err := base64.StdEncoding.DecodeString(vf.KDF.Salt)
	if err != nil {
		return nil, err
	}
	wrapKey, err := DeriveSubkey(master, salt, vaultWrapHKDFInfo+":"+vf.KeyID, 32)
	if err != nil {
		return nil, err
	}
	defer ZeroBytes(wrapKey)

	nonce, err := base64.StdEncoding.DecodeString(vf.WrappedKeys.Nonce)
	if err != nil {
		return nil, fmt.Errorf("decode wrapped key nonce: %w", err)
	}
	ct, err := base64.StdEncoding.DecodeString(vf.WrappedKeys.Ciphertext)
	if err != nil {
		return nil, fmt.Errorf("decode wrapped key ciphertext: %w", err)
	}
	rawMat, err := OpenAESGCM(wrapKey, vaultWrapAAD(vf), nonce, ct)
	if err != nil {
		return nil, err
	}
	defer ZeroBytes(rawMat)

	var mat privateKeyMaterial
	if err := json.Unmarshal(rawMat, &mat); err != nil {
		return nil, fmt.Errorf("decode private key material: %w", err)
	}
	defer func() {
		ZeroBytes(mat.KEMPrivate)
		ZeroBytes(mat.Ed25519Seed)
		ZeroBytes(mat.MLDSASeed)
	}()

	id, err := identityFromMaterial(mat)
	if err != nil {
		return nil, err
	}
	if id.KeyID != vf.KeyID || id.Suite != vf.Suite {
		id.Destroy()
		return nil, fmt.Errorf("unwrapped private key does not match vault public identity")
	}
	return id, nil
}

func writePrivateAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("create vault directory: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".loop-pqc-*")
	if err != nil {
		return fmt.Errorf("create temp vault file: %w", err)
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func (v *Vault) persistLocked() error {
	release, err := storage.LockContext(context.Background(), v.path+".lock", true)
	if err != nil {
		return fmt.Errorf("lock vault file: %w", err)
	}
	defer release()
	data, err := json.MarshalIndent(v.file, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return writePrivateAtomic(v.path, data)
}

// InitVault creates a new hybrid PQC vault in configDir and returns it unlocked
// alongside one-time authenticator app enrollment details.
func InitVault(configDir string, opts InitOptions) (*Vault, *EnrollmentResult, error) {
	if strings.TrimSpace(configDir) == "" {
		return nil, nil, fmt.Errorf("config directory is required")
	}
	if err := ValidatePassphrase(opts.Passphrase); err != nil {
		return nil, nil, err
	}
	suite, err := ParseSuite(string(opts.Suite))
	if err != nil {
		return nil, nil, err
	}
	algo, err := ParseTOTPAlgorithm(string(opts.TOTPAlgorithm))
	if err != nil {
		return nil, nil, err
	}
	kdf, err := NewKDFParams(opts.Argon2Time, opts.Argon2MemoryKB, opts.Argon2Threads)
	if err != nil {
		return nil, nil, err
	}
	id, err := GenerateIdentity(suite)
	if err != nil {
		return nil, nil, err
	}

	vf := VaultFile{
		Format:     VaultFormat,
		Suite:      suite,
		KeyID:      id.KeyID,
		CreatedAt:  time.Now().UTC().Format(time.RFC3339),
		KDF:        kdf,
		PublicKeys: id.PublicBundle(),
	}
	wrapped, err := wrapPrivateMaterial(id, opts.Passphrase, kdf, &vf)
	if err != nil {
		id.Destroy()
		return nil, nil, err
	}
	vf.WrappedKeys = wrapped

	enroll := &EnrollmentResult{
		VaultPath:   VaultPath(configDir),
		Suite:       suite,
		KeyID:       id.KeyID,
		TOTPEnabled: opts.EnableTOTP,
	}

	if opts.EnableTOTP {
		issuer := strings.TrimSpace(opts.TOTPIssuer)
		if issuer == "" {
			issuer = "loop"
		}
		account := strings.TrimSpace(opts.TOTPAccount)
		if account == "" {
			account = "pqc-vault"
		}
		rawSecret, b32Secret, err := GenerateTOTPSecret()
		if err != nil {
			id.Destroy()
			return nil, nil, err
		}
		sealedSecret, err := Seal(id, "totp-secret", rawSecret)
		ZeroBytes(rawSecret)
		if err != nil {
			id.Destroy()
			return nil, nil, err
		}
		codes, hashes, err := GenerateRecoveryCodes(DefaultRecoveryCodeCount)
		if err != nil {
			id.Destroy()
			return nil, nil, err
		}
		uri := BuildOTPAuthURI(issuer, account, b32Secret, algo, DefaultTOTPDigits, DefaultTOTPPeriod)
		qr, err := EncodeQR(uri)
		if err != nil {
			id.Destroy()
			return nil, nil, err
		}

		vf.TOTP = TOTPState{
			Enabled:        true,
			Issuer:         issuer,
			Account:        account,
			Algorithm:      algo,
			Digits:         DefaultTOTPDigits,
			Period:         DefaultTOTPPeriod,
			SealedSecret:   sealedSecret,
			RecoveryHashes: hashes,
		}
		enroll.OTPAuthURI = uri
		enroll.SecretBase32 = b32Secret
		enroll.QRText = qr.RenderTerminal(true)
		enroll.RecoveryCodes = codes
	}

	if err := signVaultManifest(id, &vf); err != nil {
		id.Destroy()
		return nil, nil, err
	}

	absDir, err := filepath.Abs(configDir)
	if err != nil {
		absDir = configDir
	}
	v := &Vault{
		dir:              absDir,
		path:             VaultPath(absDir),
		file:             vf,
		manifestVerified: true,
		identity:         id,
	}
	if err := v.persistLocked(); err != nil {
		id.Destroy()
		return nil, nil, err
	}
	return v, enroll, nil
}

// OpenVault loads pqc.vault.json and immediately verifies its hybrid Ed25519 + ML-DSA
// manifest signature before trusting any stored parameters.
func OpenVault(configDir string) (*Vault, error) {
	absDir, err := filepath.Abs(configDir)
	if err != nil {
		absDir = configDir
	}
	path := VaultPath(absDir)
	release, err := storage.LockContext(context.Background(), path+".lock", false)
	if err != nil {
		return nil, fmt.Errorf("lock vault file: %w", err)
	}
	defer release()

	data, err := storage.ReadFile(path, maxVaultBytes)
	if err != nil {
		return nil, err
	}
	var vf VaultFile
	if err := json.Unmarshal(data, &vf); err != nil {
		return nil, fmt.Errorf("parse PQC vault: %w", err)
	}
	if err := verifyVaultManifest(&vf); err != nil {
		return nil, fmt.Errorf("PQC vault manifest tampered or invalid: %w", err)
	}
	return &Vault{
		dir:              absDir,
		path:             path,
		file:             vf,
		manifestVerified: true,
	}, nil
}

// Unlock authenticates passphrase + TOTP (or one-time recovery code) and loads
// the hybrid PQC identity into RAM.
func (v *Vault) Unlock(passphrase, totpOrRecovery string) error {
	if v == nil {
		return fmt.Errorf("vault is nil")
	}
	v.mu.Lock()
	defer v.mu.Unlock()

	if v.file.TOTP.LockedUntil != "" {
		if until, err := time.Parse(time.RFC3339, v.file.TOTP.LockedUntil); err == nil && v.now().Before(until) {
			wait := until.Sub(v.now()).Round(time.Second)
			return fmt.Errorf("vault temporarily locked after repeated failed attempts; retry in %v", wait)
		}
	}

	id, err := unwrapPrivateMaterial(passphrase, &v.file)
	if err != nil {
		return fmt.Errorf("unlock PQC vault: %w", err)
	}

	if v.file.TOTP.Enabled {
		if strings.TrimSpace(totpOrRecovery) == "" {
			id.Destroy()
			return fmt.Errorf("authenticator app TOTP code (or recovery code) is required")
		}
		if v.file.TOTP.SealedSecret == nil {
			id.Destroy()
			return fmt.Errorf("vault TOTP secret is missing")
		}
		secret, openErr := Open(id, "totp-secret", v.file.TOTP.SealedSecret)
		if openErr != nil {
			id.Destroy()
			return fmt.Errorf("unseal TOTP secret: %w", openErr)
		}
		step, ok, verifyErr := VerifyTOTP(
			secret,
			totpOrRecovery,
			v.now(),
			v.file.TOTP.Algorithm,
			v.file.TOTP.Digits,
			v.file.TOTP.Period,
			v.file.TOTP.LastAcceptedStep,
		)
		ZeroBytes(secret)
		if verifyErr != nil {
			id.Destroy()
			return verifyErr
		}

		usedRecovery := false
		if !ok {
			if remaining, recOK := ConsumeRecoveryCode(v.file.TOTP.RecoveryHashes, totpOrRecovery); recOK {
				v.file.TOTP.RecoveryHashes = remaining
				usedRecovery = true
				ok = true
			}
		}
		if !ok {
			v.file.TOTP.FailedAttempts++
			if v.file.TOTP.FailedAttempts >= maxFailedTOTPBefore {
				shift := min(v.file.TOTP.FailedAttempts-maxFailedTOTPBefore, 5)
				backoff := (30 * time.Second) << uint(shift)
				v.file.TOTP.LockedUntil = v.now().UTC().Add(backoff).Format(time.RFC3339)
			}
			_ = signVaultManifest(id, &v.file)
			_ = v.persistLocked()
			id.Destroy()
			return fmt.Errorf("invalid authenticator TOTP or recovery code")
		}

		if !usedRecovery {
			v.file.TOTP.LastAcceptedStep = step
		}
		v.file.TOTP.FailedAttempts = 0
		v.file.TOTP.LockedUntil = ""
		if err := signVaultManifest(id, &v.file); err != nil {
			id.Destroy()
			return err
		}
		if err := v.persistLocked(); err != nil {
			id.Destroy()
			return err
		}
	}

	if v.identity != nil {
		v.identity.Destroy()
	}
	v.identity = id
	bumpVaultStateEpoch()
	return nil
}

// Lock wipes all decrypted private keys from RAM immediately.
func (v *Vault) Lock() {
	if v == nil {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.identity != nil {
		v.identity.Destroy()
		v.identity = nil
	}
	bumpVaultStateEpoch()
}

// Unlocked reports whether private keys are currently resident in memory.
func (v *Vault) Unlocked() bool {
	if v == nil {
		return false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.identity != nil && !v.identity.destroyed
}

// PublicBundle returns the vault's public keys (available even while locked).
func (v *Vault) PublicBundle() PublicBundle {
	if v == nil {
		return PublicBundle{}
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.file.PublicKeys
}

// Status returns a concise snapshot of vault cryptographic state.
func (v *Vault) Status() VaultStatus {
	if v == nil {
		return VaultStatus{}
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	return VaultStatus{
		Exists:            true,
		VaultPath:         v.path,
		Suite:             v.file.Suite,
		KeyID:             v.file.KeyID,
		ManifestVerified:  v.manifestVerified,
		Unlocked:          v.identity != nil && !v.identity.destroyed,
		TOTPEnabled:       v.file.TOTP.Enabled,
		TOTPAlgorithm:     v.file.TOTP.Algorithm,
		RecoveryRemaining: len(v.file.TOTP.RecoveryHashes),
		KDFSummary:        fmt.Sprintf("argon2id (t=%d, m=%dMiB, p=%d)", v.file.KDF.Time, v.file.KDF.MemoryKiB/1024, v.file.KDF.Threads),
		CreatedAt:         v.file.CreatedAt,
		RotatedAt:         v.file.RotatedAt,
	}
}

// VerifyLiveTOTP verifies a 6-digit authenticator code against the unlocked vault.
func (v *Vault) VerifyLiveTOTP(code string) error {
	if v == nil {
		return fmt.Errorf("vault is nil")
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.identity == nil || v.identity.destroyed {
		return ErrVaultLocked
	}
	if !v.file.TOTP.Enabled || v.file.TOTP.SealedSecret == nil {
		return fmt.Errorf("TOTP authenticator is not enabled on this vault")
	}
	secret, err := Open(v.identity, "totp-secret", v.file.TOTP.SealedSecret)
	if err != nil {
		return err
	}
	defer ZeroBytes(secret)
	step, ok, err := VerifyTOTP(secret, code, v.now(), v.file.TOTP.Algorithm, v.file.TOTP.Digits, v.file.TOTP.Period, v.file.TOTP.LastAcceptedStep)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("invalid authenticator TOTP code")
	}
	v.file.TOTP.LastAcceptedStep = step
	if err := signVaultManifest(v.identity, &v.file); err != nil {
		return err
	}
	return v.persistLocked()
}

// ExportTOTPEnrollment reconstructs the otpauth URI and terminal QR from the unlocked vault.
func (v *Vault) ExportTOTPEnrollment() (uri, b32, qrText string, err error) {
	if v == nil {
		return "", "", "", fmt.Errorf("vault is nil")
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.identity == nil || v.identity.destroyed {
		return "", "", "", ErrVaultLocked
	}
	if !v.file.TOTP.Enabled || v.file.TOTP.SealedSecret == nil {
		return "", "", "", fmt.Errorf("TOTP authenticator is not enabled on this vault")
	}
	secret, err := Open(v.identity, "totp-secret", v.file.TOTP.SealedSecret)
	if err != nil {
		return "", "", "", err
	}
	defer ZeroBytes(secret)
	b32 = base32NoPad.EncodeToString(secret)
	uri = BuildOTPAuthURI(v.file.TOTP.Issuer, v.file.TOTP.Account, b32, v.file.TOTP.Algorithm, v.file.TOTP.Digits, v.file.TOTP.Period)
	qr, err := EncodeQR(uri)
	if err != nil {
		return "", "", "", err
	}
	return uri, b32, qr.RenderTerminal(true), nil
}

// ResetTOTP rotates the TOTP secret and generates fresh recovery codes on an unlocked vault.
func (v *Vault) ResetTOTP(issuer, account string, algo TOTPAlgorithm) (*EnrollmentResult, error) {
	if v == nil {
		return nil, fmt.Errorf("vault is nil")
	}
	parsedAlgo, err := ParseTOTPAlgorithm(string(algo))
	if err != nil {
		return nil, err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.identity == nil || v.identity.destroyed {
		return nil, ErrVaultLocked
	}
	if strings.TrimSpace(issuer) == "" {
		issuer = v.file.TOTP.Issuer
	}
	if strings.TrimSpace(issuer) == "" {
		issuer = "loop"
	}
	if strings.TrimSpace(account) == "" {
		account = v.file.TOTP.Account
	}
	if strings.TrimSpace(account) == "" {
		account = "pqc-vault"
	}

	rawSecret, b32Secret, err := GenerateTOTPSecret()
	if err != nil {
		return nil, err
	}
	sealed, err := Seal(v.identity, "totp-secret", rawSecret)
	ZeroBytes(rawSecret)
	if err != nil {
		return nil, err
	}
	codes, hashes, err := GenerateRecoveryCodes(DefaultRecoveryCodeCount)
	if err != nil {
		return nil, err
	}
	uri := BuildOTPAuthURI(issuer, account, b32Secret, parsedAlgo, DefaultTOTPDigits, DefaultTOTPPeriod)
	qr, err := EncodeQR(uri)
	if err != nil {
		return nil, err
	}

	v.file.TOTP = TOTPState{
		Enabled:        true,
		Issuer:         issuer,
		Account:        account,
		Algorithm:      parsedAlgo,
		Digits:         DefaultTOTPDigits,
		Period:         DefaultTOTPPeriod,
		SealedSecret:   sealed,
		RecoveryHashes: hashes,
	}
	if err := signVaultManifest(v.identity, &v.file); err != nil {
		return nil, err
	}
	if err := v.persistLocked(); err != nil {
		return nil, err
	}
	return &EnrollmentResult{
		VaultPath:     v.path,
		Suite:         v.file.Suite,
		KeyID:         v.file.KeyID,
		TOTPEnabled:   true,
		OTPAuthURI:    uri,
		SecretBase32:  b32Secret,
		QRText:        qr.RenderTerminal(true),
		RecoveryCodes: codes,
	}, nil
}

// RotateKeys generates a fresh hybrid PQC keypair, re-seals TOTP and any caller-supplied
// sealed payloads via rewrap callback, and updates pqc.vault.json atomically.
func (v *Vault) RotateKeys(newPassphrase string, newSuite Suite, onRotate func(oldID, newID *Identity) error) error {
	if v == nil {
		return fmt.Errorf("vault is nil")
	}
	if err := ValidatePassphrase(newPassphrase); err != nil {
		return err
	}
	suite, err := ParseSuite(string(newSuite))
	if err != nil {
		return err
	}

	v.mu.Lock()
	defer v.mu.Unlock()
	if v.identity == nil || v.identity.destroyed {
		return ErrVaultLocked
	}
	oldID := v.identity

	newID, err := GenerateIdentity(suite)
	if err != nil {
		return err
	}
	kdf, err := NewKDFParams(v.file.KDF.Time, v.file.KDF.MemoryKiB, v.file.KDF.Threads)
	if err != nil {
		newID.Destroy()
		return err
	}

	nextFile := v.file
	nextFile.Suite = suite
	nextFile.KeyID = newID.KeyID
	nextFile.RotatedAt = v.now().UTC().Format(time.RFC3339)
	nextFile.KDF = kdf
	nextFile.PublicKeys = newID.PublicBundle()

	if nextFile.TOTP.Enabled && nextFile.TOTP.SealedSecret != nil {
		rawSecret, openErr := Open(oldID, "totp-secret", nextFile.TOTP.SealedSecret)
		if openErr != nil {
			newID.Destroy()
			return fmt.Errorf("unseal TOTP secret during rotation: %w", openErr)
		}
		resealed, sealErr := Seal(newID, "totp-secret", rawSecret)
		ZeroBytes(rawSecret)
		if sealErr != nil {
			newID.Destroy()
			return fmt.Errorf("re-seal TOTP secret during rotation: %w", sealErr)
		}
		nextFile.TOTP.SealedSecret = resealed
	}

	wrapped, err := wrapPrivateMaterial(newID, newPassphrase, kdf, &nextFile)
	if err != nil {
		newID.Destroy()
		return err
	}
	nextFile.WrappedKeys = wrapped
	if err := signVaultManifest(newID, &nextFile); err != nil {
		newID.Destroy()
		return err
	}

	if onRotate != nil {
		if err := onRotate(oldID, newID); err != nil {
			newID.Destroy()
			return err
		}
	}

	prevFile := v.file
	v.file = nextFile
	if err := v.persistLocked(); err != nil {
		v.file = prevFile
		newID.Destroy()
		return err
	}
	v.identity = newID
	oldID.Destroy()
	bumpVaultStateEpoch()
	return nil
}

// SealBytes encrypts and hybrid-signs plaintext into serialized loop-pqc-v1 JSON.
func (v *Vault) SealBytes(purpose string, plaintext []byte) ([]byte, error) {
	if v == nil {
		return nil, ErrVaultLocked
	}
	v.mu.Lock()
	id := v.identity
	v.mu.Unlock()
	if id == nil || id.destroyed {
		return nil, ErrVaultLocked
	}
	env, err := Seal(id, purpose, plaintext)
	if err != nil {
		return nil, err
	}
	out, err := json.MarshalIndent(env, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

// UnsealBytes authenticates and decrypts a serialized loop-pqc-v1 envelope.
func (v *Vault) UnsealBytes(expectedPurpose string, data []byte) ([]byte, error) {
	if v == nil {
		return nil, ErrVaultLocked
	}
	v.mu.Lock()
	id := v.identity
	v.mu.Unlock()
	if id == nil || id.destroyed {
		return nil, ErrVaultLocked
	}
	var env Envelope
	if err := json.Unmarshal(data, &env); err != nil {
		return nil, fmt.Errorf("parse PQC envelope: %w", err)
	}
	return Open(id, expectedPurpose, &env)
}

// SignBytes produces a detached hybrid Ed25519 + ML-DSA signature JSON bundle.
func (v *Vault) SignBytes(contextLabel string, msg []byte) ([]byte, error) {
	if v == nil {
		return nil, ErrVaultLocked
	}
	v.mu.Lock()
	id := v.identity
	v.mu.Unlock()
	if id == nil || id.destroyed {
		return nil, ErrVaultLocked
	}
	bundle, err := Sign(id, contextLabel, msg)
	if err != nil {
		return nil, err
	}
	out, err := json.MarshalIndent(bundle, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

// VerifyBytes checks a detached hybrid Ed25519 + ML-DSA signature JSON bundle against the vault's public keys.
func (v *Vault) VerifyBytes(expectedContext string, msg []byte, sigJSON []byte) error {
	if v == nil {
		return fmt.Errorf("vault is nil")
	}
	var bundle SignatureBundle
	if err := json.Unmarshal(sigJSON, &bundle); err != nil {
		return fmt.Errorf("parse signature bundle: %w", err)
	}
	return Verify(v.PublicBundle(), expectedContext, msg, &bundle)
}

// ChallengeAuth performs a live hybrid Ed25519 + ML-DSA challenge-response proof of key possession.
func (v *Vault) ChallengeAuth() (*SignatureBundle, error) {
	if v == nil {
		return nil, ErrVaultLocked
	}
	v.mu.Lock()
	id := v.identity
	v.mu.Unlock()
	if id == nil || id.destroyed {
		return nil, ErrVaultLocked
	}
	nonce, err := RandomBytes(32)
	if err != nil {
		return nil, err
	}
	bundle, err := Sign(id, "auth-challenge", nonce)
	if err != nil {
		return nil, err
	}
	if err := Verify(id.PublicBundle(), "auth-challenge", nonce, bundle); err != nil {
		return nil, fmt.Errorf("hybrid PQC self-authentication failed: %w", err)
	}
	return bundle, nil
}

// Active vault directory registry allows storage layers (auth, config, db) to
// transparently seal/unseal sensitive files without circular package imports.
var (
	activeVaultsMu     sync.RWMutex
	activeVaults       = make(map[string]*Vault)
	sessionEncryptDirs = make(map[string]bool)
	vaultStateEpoch    atomic.Uint64
)

func bumpVaultStateEpoch() {
	vaultStateEpoch.Add(1)
}

// VaultStateEpoch returns a monotonically increasing counter that advances whenever
// any vault is registered, unregistered, locked, unlocked, or rotated. Caches holding
// decrypted session data can key on this epoch to invalidate immediately on lock.
func VaultStateEpoch() uint64 {
	return vaultStateEpoch.Load()
}

func normalizeVaultDir(dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return ""
	}
	if abs, err := filepath.Abs(dir); err == nil {
		return filepath.Clean(abs)
	}
	return filepath.Clean(dir)
}

// RegisterActiveVault attaches an unlocked vault to a config directory.
func RegisterActiveVault(dir string, v *Vault) {
	key := normalizeVaultDir(dir)
	if key == "" || v == nil {
		return
	}
	activeVaultsMu.Lock()
	activeVaults[key] = v
	activeVaultsMu.Unlock()
	bumpVaultStateEpoch()
}

// SetSessionEncryption enables or disables per-record PQC sealing for session
// files stored under <dir>/sessions.
func SetSessionEncryption(dir string, enabled bool) {
	key := normalizeVaultDir(dir)
	if key == "" {
		return
	}
	activeVaultsMu.Lock()
	if enabled {
		sessionEncryptDirs[key] = true
	} else {
		delete(sessionEncryptDirs, key)
	}
	activeVaultsMu.Unlock()
}

// SessionEncryptionEnabled reports whether session record sealing is active for dir.
func SessionEncryptionEnabled(dir string) bool {
	key := normalizeVaultDir(dir)
	if key == "" {
		return false
	}
	activeVaultsMu.RLock()
	v := activeVaults[key]
	enabled := sessionEncryptDirs[key]
	activeVaultsMu.RUnlock()
	return enabled && v != nil && v.Unlocked()
}

// ActiveVault returns the registered vault for dir, or nil if none is active.
func ActiveVault(dir string) *Vault {
	key := normalizeVaultDir(dir)
	if key == "" {
		return nil
	}
	activeVaultsMu.RLock()
	v := activeVaults[key]
	activeVaultsMu.RUnlock()
	return v
}

// UnregisterActiveVault removes and locks the registered vault for dir.
func UnregisterActiveVault(dir string) {
	key := normalizeVaultDir(dir)
	if key == "" {
		return
	}
	activeVaultsMu.Lock()
	v := activeVaults[key]
	delete(activeVaults, key)
	delete(sessionEncryptDirs, key)
	activeVaultsMu.Unlock()
	if v != nil {
		v.Lock()
	}
	bumpVaultStateEpoch()
}

// SealIfActive seals plaintext when an unlocked PQC vault is registered for dir.
func SealIfActive(dir, purpose string, plaintext []byte) ([]byte, bool, error) {
	v := ActiveVault(dir)
	if v == nil || !v.Unlocked() {
		return plaintext, false, nil
	}
	sealed, err := v.SealBytes(purpose, plaintext)
	if err != nil {
		return nil, false, err
	}
	return sealed, true, nil
}

// UnsealIfEnvelope transparently authenticates and decrypts data if it is a loop-pqc-v1 envelope.
func UnsealIfEnvelope(dir, expectedPurpose string, data []byte) ([]byte, bool, error) {
	if !IsSealedEnvelope(data) {
		return data, false, nil
	}
	v := ActiveVault(dir)
	if v == nil || !v.Unlocked() {
		return nil, true, fmt.Errorf("%s is PQC-encrypted: %w", expectedPurpose, ErrVaultLocked)
	}
	plain, err := v.UnsealBytes(expectedPurpose, data)
	if err != nil {
		return nil, true, err
	}
	return plain, true, nil
}

// SensitiveFileStatus describes the on-disk encryption state of one sensitive loop file.
type SensitiveFileStatus struct {
	Name   string
	Path   string
	Exists bool
	Sealed bool
}

var sensitiveFileSpecs = []struct {
	name    string
	purpose string
}{
	{name: "auth.json", purpose: "file:auth.json"},
	{name: "providers.json", purpose: "file:providers.json"},
	{name: "mcp.json", purpose: "file:mcp.json"},
}

// SensitiveFileStatuses inspects whether auth.json, providers.json, and mcp.json are PQC-sealed.
func SensitiveFileStatuses(configDir string) []SensitiveFileStatus {
	out := make([]SensitiveFileStatus, 0, len(sensitiveFileSpecs))
	for _, spec := range sensitiveFileSpecs {
		p := filepath.Join(configDir, spec.name)
		st := SensitiveFileStatus{Name: spec.name, Path: p}
		if data, err := storage.ReadFile(p, 16<<20); err == nil {
			st.Exists = true
			st.Sealed = IsSealedEnvelope(data)
		}
		out = append(out, st)
	}
	return out
}

// SealSensitiveFiles encrypts any existing plaintext auth.json, providers.json, and mcp.json
// files in configDir using the unlocked vault.
func SealSensitiveFiles(configDir string, v *Vault) ([]string, error) {
	if v == nil || !v.Unlocked() {
		return nil, ErrVaultLocked
	}
	var sealedNames []string
	for _, spec := range sensitiveFileSpecs {
		p := filepath.Join(configDir, spec.name)
		data, err := storage.ReadFile(p, 16<<20)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return sealedNames, fmt.Errorf("read %s: %w", spec.name, err)
		}
		if IsSealedEnvelope(data) {
			continue
		}
		sealed, err := v.SealBytes(spec.purpose, data)
		if err != nil {
			return sealedNames, fmt.Errorf("seal %s: %w", spec.name, err)
		}
		if err := writePrivateAtomic(p, sealed); err != nil {
			return sealedNames, fmt.Errorf("write sealed %s: %w", spec.name, err)
		}
		sealedNames = append(sealedNames, spec.name)
	}
	return sealedNames, nil
}

// RewrapSensitiveFiles decrypts any PQC-sealed sensitive files with oldID and re-seals
// them with newID during key rotation.
func RewrapSensitiveFiles(configDir string, oldID, newID *Identity) ([]string, error) {
	if oldID == nil || newID == nil {
		return nil, fmt.Errorf("rotation identities are required")
	}
	var rotated []string
	for _, spec := range sensitiveFileSpecs {
		p := filepath.Join(configDir, spec.name)
		data, err := storage.ReadFile(p, 16<<20)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return rotated, fmt.Errorf("read %s: %w", spec.name, err)
		}
		var plaintext []byte
		if IsSealedEnvelope(data) {
			var env Envelope
			if err := json.Unmarshal(data, &env); err != nil {
				return rotated, fmt.Errorf("parse %s envelope: %w", spec.name, err)
			}
			plaintext, err = Open(oldID, spec.purpose, &env)
			if err != nil {
				return rotated, fmt.Errorf("unseal %s: %w", spec.name, err)
			}
		} else {
			plaintext = data
		}
		env, err := Seal(newID, spec.purpose, plaintext)
		ZeroBytes(plaintext)
		if err != nil {
			return rotated, fmt.Errorf("re-seal %s: %w", spec.name, err)
		}
		out, err := json.MarshalIndent(env, "", "  ")
		if err != nil {
			return rotated, err
		}
		out = append(out, '\n')
		if err := writePrivateAtomic(p, out); err != nil {
			return rotated, fmt.Errorf("write rotated %s: %w", spec.name, err)
		}
		rotated = append(rotated, spec.name)
	}
	return rotated, nil
}
