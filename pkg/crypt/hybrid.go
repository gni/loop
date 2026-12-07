package crypt

import (
	"bytes"
	"crypto/ed25519"
	"crypto/hpke"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	"github.com/cloudflare/circl/sign/mldsa/mldsa87"
)

const (
	hpkeInfoPrefix = "loop-pqc-v1:hpke:"
	envelopeSigCtx = "loop-pqc-v1:envelope"
	detachedSigCtx = "loop-pqc-v1:detached:"
	manifestSigCtx = "loop-pqc-v1:vault-manifest"
)

// privateKeyMaterial is the JSON payload wrapped inside pqc.vault.json via Argon2id + AES-256-GCM.
type privateKeyMaterial struct {
	Suite       Suite  `json:"suite"`
	KEMPrivate  []byte `json:"kem_private"`
	Ed25519Seed []byte `json:"ed25519_seed"`
	MLDSASeed   []byte `json:"mldsa_seed"`
}

// Identity holds an unlocked hybrid PQC encryption + authentication keypair in memory.
type Identity struct {
	Suite       Suite
	KeyID       string
	kemPriv     hpke.PrivateKey
	kemPub      hpke.PublicKey
	edPriv      ed25519.PrivateKey
	edPub       ed25519.PublicKey
	mldsa65Priv *mldsa65.PrivateKey
	mldsa65Pub  *mldsa65.PublicKey
	mldsa87Priv *mldsa87.PrivateKey
	mldsa87Pub  *mldsa87.PublicKey

	rawKEMPriv []byte
	rawEdSeed  []byte
	rawDSASeed []byte
	rawDSAPub  []byte
	destroyed  bool
}

func hpkeKEMForSuite(suite Suite) (hpke.KEM, error) {
	switch suite {
	case SuiteStandard:
		return hpke.MLKEM768X25519(), nil
	case SuiteHigh:
		return hpke.MLKEM1024P384(), nil
	default:
		return nil, fmt.Errorf("unsupported PQC suite %q", suite)
	}
}

func computeKeyID(suite Suite, kemPub, edPub, mldsaPub []byte) string {
	sum := SumSHA3256(
		[]byte("loop-pqc-keyid-v1\x00"),
		[]byte(suite), []byte{0},
		kemPub, []byte{0},
		edPub, []byte{0},
		mldsaPub,
	)
	return hex.EncodeToString(sum[:16])
}

// GenerateIdentity creates a fresh hybrid KEM + hybrid Ed25519/ML-DSA identity.
func GenerateIdentity(suite Suite) (*Identity, error) {
	parsed, err := ParseSuite(string(suite))
	if err != nil {
		return nil, err
	}
	kem, err := hpkeKEMForSuite(parsed)
	if err != nil {
		return nil, err
	}
	kemPriv, err := kem.GenerateKey()
	if err != nil {
		return nil, fmt.Errorf("generate hybrid HPKE key: %w", err)
	}
	kemBytes, err := kemPriv.Bytes()
	if err != nil {
		return nil, fmt.Errorf("serialize hybrid HPKE key: %w", err)
	}
	edSeed, err := RandomBytes(ed25519.SeedSize)
	if err != nil {
		ZeroBytes(kemBytes)
		return nil, err
	}
	dsaSeed, err := RandomBytes(mldsa65.SeedSize) // 32 bytes for both ML-DSA-65 and ML-DSA-87
	if err != nil {
		ZeroBytes(kemBytes)
		ZeroBytes(edSeed)
		return nil, err
	}
	mat := privateKeyMaterial{
		Suite:       parsed,
		KEMPrivate:  kemBytes,
		Ed25519Seed: edSeed,
		MLDSASeed:   dsaSeed,
	}
	id, err := identityFromMaterial(mat)
	ZeroBytes(kemBytes)
	ZeroBytes(edSeed)
	ZeroBytes(dsaSeed)
	return id, err
}

func identityFromMaterial(mat privateKeyMaterial) (*Identity, error) {
	suite, err := ParseSuite(string(mat.Suite))
	if err != nil {
		return nil, err
	}
	kem, err := hpkeKEMForSuite(suite)
	if err != nil {
		return nil, err
	}
	kemPriv, err := kem.NewPrivateKey(mat.KEMPrivate)
	if err != nil {
		return nil, fmt.Errorf("deserialize hybrid HPKE key: %w", err)
	}
	if len(mat.Ed25519Seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("invalid Ed25519 seed size")
	}
	edPriv := ed25519.NewKeyFromSeed(mat.Ed25519Seed)
	edPub := edPriv.Public().(ed25519.PublicKey)

	id := &Identity{
		Suite:      suite,
		kemPriv:    kemPriv,
		kemPub:     kemPriv.PublicKey(),
		edPriv:     edPriv,
		edPub:      edPub,
		rawKEMPriv: append([]byte(nil), mat.KEMPrivate...),
		rawEdSeed:  append([]byte(nil), mat.Ed25519Seed...),
		rawDSASeed: append([]byte(nil), mat.MLDSASeed...),
	}

	switch suite {
	case SuiteStandard:
		if len(mat.MLDSASeed) != mldsa65.SeedSize {
			id.Destroy()
			return nil, fmt.Errorf("invalid ML-DSA-65 seed size")
		}
		var seed [mldsa65.SeedSize]byte
		copy(seed[:], mat.MLDSASeed)
		pub, priv := mldsa65.NewKeyFromSeed(&seed)
		ZeroBytes(seed[:])
		pubBytes, err := pub.MarshalBinary()
		if err != nil {
			id.Destroy()
			return nil, err
		}
		id.mldsa65Pub = pub
		id.mldsa65Priv = priv
		id.rawDSAPub = pubBytes
	case SuiteHigh:
		if len(mat.MLDSASeed) != mldsa87.SeedSize {
			id.Destroy()
			return nil, fmt.Errorf("invalid ML-DSA-87 seed size")
		}
		var seed [mldsa87.SeedSize]byte
		copy(seed[:], mat.MLDSASeed)
		pub, priv := mldsa87.NewKeyFromSeed(&seed)
		ZeroBytes(seed[:])
		pubBytes, err := pub.MarshalBinary()
		if err != nil {
			id.Destroy()
			return nil, err
		}
		id.mldsa87Pub = pub
		id.mldsa87Priv = priv
		id.rawDSAPub = pubBytes
	}

	id.KeyID = computeKeyID(suite, id.kemPub.Bytes(), edPub, id.rawDSAPub)
	return id, nil
}

func (id *Identity) exportMaterial() privateKeyMaterial {
	return privateKeyMaterial{
		Suite:       id.Suite,
		KEMPrivate:  append([]byte(nil), id.rawKEMPriv...),
		Ed25519Seed: append([]byte(nil), id.rawEdSeed...),
		MLDSASeed:   append([]byte(nil), id.rawDSASeed...),
	}
}

// PublicBundle returns the shareable hybrid public key bundle for this identity.
func (id *Identity) PublicBundle() PublicBundle {
	if id == nil {
		return PublicBundle{}
	}
	return PublicBundle{
		Suite:   id.Suite,
		KeyID:   id.KeyID,
		KEM:     base64.StdEncoding.EncodeToString(id.kemPub.Bytes()),
		Ed25519: base64.StdEncoding.EncodeToString(id.edPub),
		MLDSA:   base64.StdEncoding.EncodeToString(id.rawDSAPub),
	}
}

// Destroy wipes private key seed material from memory.
func (id *Identity) Destroy() {
	if id == nil {
		return
	}
	ZeroBytes(id.rawKEMPriv)
	ZeroBytes(id.rawEdSeed)
	ZeroBytes(id.rawDSASeed)
	ZeroBytes(id.edPriv)
	id.rawKEMPriv = nil
	id.rawEdSeed = nil
	id.rawDSASeed = nil
	id.edPriv = nil
	id.kemPriv = nil
	id.mldsa65Priv = nil
	id.mldsa87Priv = nil
	id.destroyed = true
}

func appendLenPrefixed(dst *bytes.Buffer, item []byte) {
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(item)))
	dst.Write(lenBuf[:])
	dst.Write(item)
}

func envelopeAAD(suite Suite, keyID, purpose string) []byte {
	var b bytes.Buffer
	appendLenPrefixed(&b, []byte(EnvelopeFormat))
	appendLenPrefixed(&b, []byte(suite))
	appendLenPrefixed(&b, []byte(keyID))
	appendLenPrefixed(&b, []byte(purpose))
	return b.Bytes()
}

func envelopeTranscript(env *Envelope, encBytes, ctBytes []byte) []byte {
	var b bytes.Buffer
	appendLenPrefixed(&b, []byte(env.Format))
	appendLenPrefixed(&b, []byte(env.Suite))
	appendLenPrefixed(&b, []byte(env.KeyID))
	appendLenPrefixed(&b, []byte(env.Purpose))
	appendLenPrefixed(&b, []byte(env.CreatedAt))
	appendLenPrefixed(&b, encBytes)
	appendLenPrefixed(&b, ctBytes)
	sum := SumSHA3256(b.Bytes())
	return sum[:]
}

func (id *Identity) signHybrid(sigCtx string, msg []byte) (sigEd, sigMLDSA []byte, err error) {
	if id == nil || id.destroyed {
		return nil, nil, fmt.Errorf("PQC identity is locked or destroyed")
	}
	// Domain-separate Ed25519 explicitly to match ML-DSA's FIPS 204 context binding.
	var edInput bytes.Buffer
	appendLenPrefixed(&edInput, []byte(sigCtx))
	appendLenPrefixed(&edInput, msg)
	edDigest := SumSHA3256(edInput.Bytes())
	sigEd = ed25519.Sign(id.edPriv, edDigest[:])

	ctxBytes := []byte(sigCtx)
	switch id.Suite {
	case SuiteStandard:
		sigMLDSA = make([]byte, mldsa65.SignatureSize)
		if err := mldsa65.SignTo(id.mldsa65Priv, msg, ctxBytes, true, sigMLDSA); err != nil {
			return nil, nil, fmt.Errorf("ML-DSA-65 sign: %w", err)
		}
	case SuiteHigh:
		sigMLDSA = make([]byte, mldsa87.SignatureSize)
		if err := mldsa87.SignTo(id.mldsa87Priv, msg, ctxBytes, true, sigMLDSA); err != nil {
			return nil, nil, fmt.Errorf("ML-DSA-87 sign: %w", err)
		}
	default:
		return nil, nil, fmt.Errorf("unsupported suite %q", id.Suite)
	}
	return sigEd, sigMLDSA, nil
}

func verifyHybridWithBundle(pub PublicBundle, sigCtx string, msg, sigEd, sigMLDSA []byte) error {
	suite, err := ParseSuite(string(pub.Suite))
	if err != nil {
		return err
	}
	kemBytes, err := base64.StdEncoding.DecodeString(pub.KEM)
	if err != nil || len(kemBytes) == 0 {
		return fmt.Errorf("invalid KEM public key")
	}
	edBytes, err := base64.StdEncoding.DecodeString(pub.Ed25519)
	if err != nil || len(edBytes) != ed25519.PublicKeySize {
		return fmt.Errorf("invalid Ed25519 public key")
	}
	dsaBytes, err := base64.StdEncoding.DecodeString(pub.MLDSA)
	if err != nil || len(dsaBytes) == 0 {
		return fmt.Errorf("invalid ML-DSA public key")
	}
	if wantID := computeKeyID(suite, kemBytes, edBytes, dsaBytes); pub.KeyID != "" && pub.KeyID != wantID {
		return fmt.Errorf("public key fingerprint mismatch")
	}

	var edInput bytes.Buffer
	appendLenPrefixed(&edInput, []byte(sigCtx))
	appendLenPrefixed(&edInput, msg)
	edDigest := SumSHA3256(edInput.Bytes())
	if !ed25519.Verify(ed25519.PublicKey(edBytes), edDigest[:], sigEd) {
		return fmt.Errorf("Ed25519 signature verification failed")
	}

	ctxBytes := []byte(sigCtx)
	switch suite {
	case SuiteStandard:
		var pk mldsa65.PublicKey
		if err := pk.UnmarshalBinary(dsaBytes); err != nil {
			return fmt.Errorf("decode ML-DSA-65 public key: %w", err)
		}
		if len(sigMLDSA) != mldsa65.SignatureSize || !mldsa65.Verify(&pk, msg, ctxBytes, sigMLDSA) {
			return fmt.Errorf("ML-DSA-65 signature verification failed")
		}
	case SuiteHigh:
		var pk mldsa87.PublicKey
		if err := pk.UnmarshalBinary(dsaBytes); err != nil {
			return fmt.Errorf("decode ML-DSA-87 public key: %w", err)
		}
		if len(sigMLDSA) != mldsa87.SignatureSize || !mldsa87.Verify(&pk, msg, ctxBytes, sigMLDSA) {
			return fmt.Errorf("ML-DSA-87 signature verification failed")
		}
	default:
		return fmt.Errorf("unsupported suite %q", suite)
	}
	return nil
}

// Seal encrypts plaintext with hybrid ML-KEM+ECDH HPKE + AES-256-GCM bound to purpose,
// then signs the envelope with BOTH Ed25519 and FIPS 204 ML-DSA.
func Seal(id *Identity, purpose string, plaintext []byte) (*Envelope, error) {
	if id == nil || id.destroyed {
		return nil, fmt.Errorf("PQC identity is locked")
	}
	purpose = strings.TrimSpace(purpose)
	if purpose == "" {
		return nil, fmt.Errorf("envelope purpose is required")
	}
	info := []byte(hpkeInfoPrefix + string(id.Suite) + ":" + purpose)
	aad := envelopeAAD(id.Suite, id.KeyID, purpose)

	enc, sender, err := hpke.NewSender(id.kemPub, hpke.HKDFSHA512(), hpke.AES256GCM(), info)
	if err != nil {
		return nil, fmt.Errorf("init HPKE sender: %w", err)
	}
	ct, err := sender.Seal(aad, plaintext)
	if err != nil {
		return nil, fmt.Errorf("HPKE seal: %w", err)
	}

	env := &Envelope{
		Format:     EnvelopeFormat,
		Suite:      id.Suite,
		KeyID:      id.KeyID,
		Purpose:    purpose,
		CreatedAt:  time.Now().UTC().Format(time.RFC3339Nano),
		Enc:        base64.StdEncoding.EncodeToString(enc),
		Ciphertext: base64.StdEncoding.EncodeToString(ct),
	}
	transcript := envelopeTranscript(env, enc, ct)
	sigEd, sigDSA, err := id.signHybrid(envelopeSigCtx, transcript)
	if err != nil {
		return nil, err
	}
	env.SigEd25519 = base64.StdEncoding.EncodeToString(sigEd)
	env.SigMLDSA = base64.StdEncoding.EncodeToString(sigDSA)
	return env, nil
}

// Open verifies BOTH hybrid signatures (Ed25519 + ML-DSA) first, enforces purpose
// binding, and then decapsulates & decrypts the HPKE + AES-256-GCM payload.
func Open(id *Identity, expectedPurpose string, env *Envelope) ([]byte, error) {
	if id == nil || id.destroyed {
		return nil, fmt.Errorf("PQC identity is locked")
	}
	if env == nil {
		return nil, fmt.Errorf("envelope is nil")
	}
	if env.Format != EnvelopeFormat {
		return nil, fmt.Errorf("unsupported envelope format %q", env.Format)
	}
	if expectedPurpose != "" && env.Purpose != expectedPurpose {
		return nil, fmt.Errorf("envelope purpose mismatch: got %q, want %q", env.Purpose, expectedPurpose)
	}
	if env.KeyID != id.KeyID || env.Suite != id.Suite {
		return nil, fmt.Errorf("envelope key mismatch (key_id=%s suite=%s)", env.KeyID, env.Suite)
	}

	enc, err := base64.StdEncoding.DecodeString(env.Enc)
	if err != nil {
		return nil, fmt.Errorf("decode encapsulated key: %w", err)
	}
	ct, err := base64.StdEncoding.DecodeString(env.Ciphertext)
	if err != nil {
		return nil, fmt.Errorf("decode ciphertext: %w", err)
	}
	sigEd, err := base64.StdEncoding.DecodeString(env.SigEd25519)
	if err != nil {
		return nil, fmt.Errorf("decode Ed25519 signature: %w", err)
	}
	sigDSA, err := base64.StdEncoding.DecodeString(env.SigMLDSA)
	if err != nil {
		return nil, fmt.Errorf("decode ML-DSA signature: %w", err)
	}

	// Encrypt-then-Sign: verify both classical and post-quantum signatures before decapsulating.
	transcript := envelopeTranscript(env, enc, ct)
	if err := verifyHybridWithBundle(id.PublicBundle(), envelopeSigCtx, transcript, sigEd, sigDSA); err != nil {
		return nil, fmt.Errorf("envelope authentication failed: %w", err)
	}

	info := []byte(hpkeInfoPrefix + string(id.Suite) + ":" + env.Purpose)
	aad := envelopeAAD(id.Suite, id.KeyID, env.Purpose)
	recipient, err := hpke.NewRecipient(enc, id.kemPriv, hpke.HKDFSHA512(), hpke.AES256GCM(), info)
	if err != nil {
		return nil, fmt.Errorf("init HPKE recipient: %w", err)
	}
	plaintext, err := recipient.Open(aad, ct)
	if err != nil {
		return nil, fmt.Errorf("HPKE open failed: %w", err)
	}
	return plaintext, nil
}

// Sign produces a detached hybrid Ed25519 + FIPS 204 ML-DSA signature over msg.
func Sign(id *Identity, contextLabel string, msg []byte) (*SignatureBundle, error) {
	if id == nil || id.destroyed {
		return nil, fmt.Errorf("PQC identity is locked")
	}
	contextLabel = strings.TrimSpace(contextLabel)
	if contextLabel == "" {
		contextLabel = "file"
	}
	digest := SumSHA3256(msg)
	createdAt := time.Now().UTC().Format(time.RFC3339Nano)
	var transcript bytes.Buffer
	appendLenPrefixed(&transcript, []byte(SignatureFormat))
	appendLenPrefixed(&transcript, []byte(id.Suite))
	appendLenPrefixed(&transcript, []byte(id.KeyID))
	appendLenPrefixed(&transcript, []byte(contextLabel))
	appendLenPrefixed(&transcript, []byte(createdAt))
	appendLenPrefixed(&transcript, digest[:])

	sigEd, sigDSA, err := id.signHybrid(detachedSigCtx+contextLabel, transcript.Bytes())
	if err != nil {
		return nil, err
	}
	return &SignatureBundle{
		Format:     SignatureFormat,
		Suite:      id.Suite,
		KeyID:      id.KeyID,
		Context:    contextLabel,
		DigestSHA3: hex.EncodeToString(digest[:]),
		CreatedAt:  createdAt,
		SigEd25519: base64.StdEncoding.EncodeToString(sigEd),
		SigMLDSA:   base64.StdEncoding.EncodeToString(sigDSA),
	}, nil
}

// Verify checks a detached hybrid Ed25519 + ML-DSA signature against a public bundle.
func Verify(pub PublicBundle, expectedContext string, msg []byte, bundle *SignatureBundle) error {
	if bundle == nil {
		return fmt.Errorf("signature bundle is nil")
	}
	if bundle.Format != SignatureFormat {
		return fmt.Errorf("unsupported signature format %q", bundle.Format)
	}
	if expectedContext != "" && bundle.Context != expectedContext {
		return fmt.Errorf("signature context mismatch: got %q, want %q", bundle.Context, expectedContext)
	}
	if bundle.KeyID != pub.KeyID || bundle.Suite != pub.Suite {
		return fmt.Errorf("signature key mismatch")
	}
	digest := SumSHA3256(msg)
	if !strings.EqualFold(bundle.DigestSHA3, hex.EncodeToString(digest[:])) {
		return fmt.Errorf("message SHA3-256 digest mismatch")
	}
	sigEd, err := base64.StdEncoding.DecodeString(bundle.SigEd25519)
	if err != nil {
		return fmt.Errorf("decode Ed25519 signature: %w", err)
	}
	sigDSA, err := base64.StdEncoding.DecodeString(bundle.SigMLDSA)
	if err != nil {
		return fmt.Errorf("decode ML-DSA signature: %w", err)
	}

	var transcript bytes.Buffer
	appendLenPrefixed(&transcript, []byte(bundle.Format))
	appendLenPrefixed(&transcript, []byte(bundle.Suite))
	appendLenPrefixed(&transcript, []byte(bundle.KeyID))
	appendLenPrefixed(&transcript, []byte(bundle.Context))
	appendLenPrefixed(&transcript, []byte(bundle.CreatedAt))
	appendLenPrefixed(&transcript, digest[:])

	return verifyHybridWithBundle(pub, detachedSigCtx+bundle.Context, transcript.Bytes(), sigEd, sigDSA)
}

// IsSealedEnvelope reports whether raw JSON bytes represent a loop-pqc-v1 envelope.
func IsSealedEnvelope(data []byte) bool {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) < 2 || trimmed[0] != '{' || !bytes.Contains(trimmed, []byte(`"`+EnvelopeFormat+`"`)) {
		return false
	}
	var header struct {
		Format string `json:"format"`
	}
	return json.Unmarshal(trimmed, &header) == nil && header.Format == EnvelopeFormat
}
