package commands

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"loop/pkg/agent"
	"loop/pkg/crypt"
	"loop/pkg/resources"
)

func handleCryptCommand(a *agent.Agent, parts []string, w io.Writer) {
	if a == nil {
		fmt.Fprintln(w, "agent is unavailable.")
		return
	}
	configDir := resources.AgentDirectory(a.ConfigPath)
	if len(parts) < 2 {
		renderCryptStatus(a, configDir, w)
		return
	}
	sub := strings.ToLower(strings.TrimSpace(parts[1]))
	switch sub {
	case "status":
		renderCryptStatus(a, configDir, w)
	case "lock":
		v := crypt.ActiveVault(configDir)
		if v == nil || !v.Unlocked() {
			fmt.Fprintln(w, "PQC vault is already locked.")
			return
		}
		v.Lock()
		crypt.SetSessionEncryption(configDir, false)
		fmt.Fprintln(w, "PQC vault locked and decrypted private keys wiped from RAM.")
	case "seal":
		v := crypt.ActiveVault(configDir)
		if v == nil || !v.Unlocked() {
			fmt.Fprintln(w, "PQC vault is locked. Start loop with --pqc or run 'loop crypt seal'.")
			return
		}
		sealed, err := crypt.SealSensitiveFiles(configDir, v)
		if err != nil {
			fmt.Fprintf(w, "seal failed: %v\n", err)
			return
		}
		if len(sealed) == 0 {
			fmt.Fprintln(w, "all present sensitive files (auth.json, providers.json, mcp.json) are already PQC-sealed.")
			return
		}
		fmt.Fprintf(w, "PQC-sealed sensitive files: %s\n", strings.Join(sealed, ", "))
	case "auth", "challenge":
		v := crypt.ActiveVault(configDir)
		if v == nil || !v.Unlocked() {
			fmt.Fprintln(w, "PQC vault is locked. Start loop with --pqc to authenticate with hybrid Ed25519 + ML-DSA.")
			return
		}
		bundle, err := v.ChallengeAuth()
		if err != nil {
			fmt.Fprintf(w, "PQC authentication failed: %v\n", err)
			return
		}
		fmt.Fprintf(w, "OK: hybrid PQC challenge-response verified (suite=%s key_id=%s digest=%s)\n",
			bundle.Suite, bundle.KeyID, bundle.DigestSHA3[:16])
	case "totp":
		handleCryptTOTPSubcommand(configDir, parts[2:], w)
	case "encrypt":
		handleCryptEncryptFile(a, configDir, parts[2:], w)
	case "decrypt":
		handleCryptDecryptFile(a, configDir, parts[2:], w)
	case "sign":
		handleCryptSignFile(a, configDir, parts[2:], w)
	case "verify":
		handleCryptVerifyFile(a, configDir, parts[2:], w)
	default:
		fmt.Fprintln(w, "usage: /crypt [status | auth | seal | lock | totp [qr|verify <code>] | encrypt <file> [out] | decrypt <file> [out] | sign <file> [sig] | verify <file> <sig>]")
	}
}

func renderCryptStatus(a *agent.Agent, configDir string, w io.Writer) {
	cfgEnabled := false
	strictTLS := false
	cfgSuite := string(crypt.SuiteStandard)
	encryptSessions := false
	if a.Config != nil {
		cfgEnabled = a.Config.Crypt.Enabled
		strictTLS = a.Config.Crypt.StrictTLS
		if a.Config.Crypt.Suite != "" {
			cfgSuite = a.Config.Crypt.Suite
		}
		encryptSessions = a.Config.Crypt.EncryptSessions
	}

	fmt.Fprintf(w, "PQC mode:          %s (suite=%s, strict_tls=%v, encrypt_sessions=%v)\n",
		onOffLabel(cfgEnabled), cfgSuite, strictTLS, encryptSessions)

	if !crypt.VaultExists(configDir) {
		fmt.Fprintf(w, "PQC vault:         not initialized (%s)\n", crypt.VaultPath(configDir))
		fmt.Fprintln(w, "  run 'loop crypt init' in your shell to generate ML-KEM + ML-DSA/Ed25519 keys and enroll an authenticator app.")
	} else {
		v := crypt.ActiveVault(configDir)
		var st crypt.VaultStatus
		if v != nil {
			st = v.Status()
		} else if opened, err := crypt.OpenVault(configDir); err == nil {
			st = opened.Status()
		} else {
			fmt.Fprintf(w, "PQC vault:         ERROR (%v)\n", err)
		}
		if st.Exists {
			lockLabel := "locked"
			if st.Unlocked {
				lockLabel = "unlocked in RAM"
			}
			fmt.Fprintf(w, "PQC vault:         %s (%s)\n", st.VaultPath, lockLabel)
			fmt.Fprintf(w, "  Key ID:          %s (suite=%s)\n", st.KeyID, st.Suite)
			fmt.Fprintf(w, "  Manifest sig:    verified (hybrid Ed25519 + FIPS 204 ML-DSA)\n")
			fmt.Fprintf(w, "  KDF:             %s\n", st.KDFSummary)
			if st.TOTPEnabled {
				fmt.Fprintf(w, "  Authenticator:   enabled (TOTP %s, %d recovery codes remaining)\n", st.TOTPAlgorithm, st.RecoveryRemaining)
			} else {
				fmt.Fprintln(w, "  Authenticator:   disabled")
			}
		}
	}

	fmt.Fprintln(w, "Sensitive files:")
	for _, f := range crypt.SensitiveFileStatuses(configDir) {
		state := "absent"
		if f.Exists {
			if f.Sealed {
				state = "PQC-sealed (loop-pqc-v1)"
			} else {
				state = "plaintext"
			}
		}
		fmt.Fprintf(w, "  %-16s %s\n", f.Name, state)
	}

	obs := crypt.LastTLSObservations()
	if len(obs) == 0 {
		fmt.Fprintln(w, "TLS handshakes:    none observed yet in this session")
	} else {
		fmt.Fprintln(w, "Observed TLS handshakes:")
		for _, o := range obs {
			pqTag := "classical fallback"
			if o.IsPostQuantum {
				pqTag = "post-quantum hybrid"
			}
			fmt.Fprintf(w, "  %s: %s, KEX=%s (%s), Cert=%s, Cipher=%s\n",
				o.Host, o.Version, o.Curve, pqTag, o.PeerCertAlgo, o.CipherSuite)
		}
	}
	fmt.Fprintln(w, "commands: /crypt status | /crypt auth | /crypt seal | /crypt lock | /crypt totp [qr|verify] | /crypt encrypt|decrypt|sign|verify")
}

func handleCryptTOTPSubcommand(configDir string, args []string, w io.Writer) {
	v := crypt.ActiveVault(configDir)
	if v == nil || !v.Unlocked() {
		fmt.Fprintln(w, "PQC vault is locked. Start loop with --pqc or run 'loop crypt totp'.")
		return
	}
	if len(args) == 0 {
		fmt.Fprintln(w, "usage: /crypt totp [qr | verify <code>]")
		return
	}
	switch strings.ToLower(strings.TrimSpace(args[0])) {
	case "qr":
		uri, b32, qrText, err := v.ExportTOTPEnrollment()
		if err != nil {
			fmt.Fprintf(w, "error: %v\n", err)
			return
		}
		fmt.Fprint(w, qrText)
		fmt.Fprintf(w, "\nManual key (Base32): %s\nURI: %s\n", b32, uri)
	case "verify":
		if len(args) < 2 {
			fmt.Fprintln(w, "usage: /crypt totp verify <6-digit-code>")
			return
		}
		if err := v.VerifyLiveTOTP(args[1]); err != nil {
			fmt.Fprintf(w, "TOTP verification failed: %v\n", err)
			return
		}
		fmt.Fprintln(w, "OK: authenticator app code verified.")
	default:
		fmt.Fprintln(w, "usage: /crypt totp [qr | verify <code>]")
	}
}

func handleCryptEncryptFile(a *agent.Agent, configDir string, args []string, w io.Writer) {
	if len(args) < 1 {
		fmt.Fprintln(w, "usage: /crypt encrypt <file> [out]")
		return
	}
	v := crypt.ActiveVault(configDir)
	if v == nil || !v.Unlocked() {
		fmt.Fprintln(w, "PQC vault is locked. Start loop with --pqc first.")
		return
	}
	inPath, err := a.SafePath(args[0])
	if err != nil {
		fmt.Fprintf(w, "invalid path: %v\n", err)
		return
	}
	outRel := args[0] + ".pqc"
	if len(args) >= 2 {
		outRel = args[1]
	}
	outPath, err := a.SafePath(outRel)
	if err != nil {
		fmt.Fprintf(w, "invalid output path: %v\n", err)
		return
	}
	plain, err := os.ReadFile(inPath)
	if err != nil {
		fmt.Fprintf(w, "read failed: %v\n", err)
		return
	}
	defer crypt.ZeroBytes(plain)
	sealed, err := v.SealBytes("file:"+filepath.Base(inPath), plain)
	if err != nil {
		fmt.Fprintf(w, "encrypt failed: %v\n", err)
		return
	}
	if err := os.WriteFile(outPath, sealed, 0600); err != nil {
		fmt.Fprintf(w, "write failed: %v\n", err)
		return
	}
	fmt.Fprintf(w, "encrypted and hybrid-signed %s -> %s (%d bytes)\n", inPath, outPath, len(sealed))
}

func handleCryptDecryptFile(a *agent.Agent, configDir string, args []string, w io.Writer) {
	if len(args) < 1 {
		fmt.Fprintln(w, "usage: /crypt decrypt <file> [out]")
		return
	}
	v := crypt.ActiveVault(configDir)
	if v == nil || !v.Unlocked() {
		fmt.Fprintln(w, "PQC vault is locked. Start loop with --pqc first.")
		return
	}
	inPath, err := a.SafePath(args[0])
	if err != nil {
		fmt.Fprintf(w, "invalid path: %v\n", err)
		return
	}
	data, err := os.ReadFile(inPath)
	if err != nil {
		fmt.Fprintf(w, "read failed: %v\n", err)
		return
	}
	plain, err := v.UnsealBytes("", data)
	if err != nil {
		fmt.Fprintf(w, "decrypt failed: %v\n", err)
		return
	}
	defer crypt.ZeroBytes(plain)
	if len(args) < 2 {
		outPath := strings.TrimSuffix(inPath, ".pqc")
		if outPath == inPath {
			outPath = inPath + ".dec"
		}
		if err := os.WriteFile(outPath, plain, 0600); err != nil {
			fmt.Fprintf(w, "write failed: %v\n", err)
			return
		}
		fmt.Fprintf(w, "verified and decrypted %s -> %s (%d bytes)\n", inPath, outPath, len(plain))
		return
	}
	outPath, err := a.SafePath(args[1])
	if err != nil {
		fmt.Fprintf(w, "invalid output path: %v\n", err)
		return
	}
	if err := os.WriteFile(outPath, plain, 0600); err != nil {
		fmt.Fprintf(w, "write failed: %v\n", err)
		return
	}
	fmt.Fprintf(w, "verified and decrypted %s -> %s (%d bytes)\n", inPath, outPath, len(plain))
}

func handleCryptSignFile(a *agent.Agent, configDir string, args []string, w io.Writer) {
	if len(args) < 1 {
		fmt.Fprintln(w, "usage: /crypt sign <file> [sig-file]")
		return
	}
	v := crypt.ActiveVault(configDir)
	if v == nil || !v.Unlocked() {
		fmt.Fprintln(w, "PQC vault is locked. Start loop with --pqc first.")
		return
	}
	inPath, err := a.SafePath(args[0])
	if err != nil {
		fmt.Fprintf(w, "invalid path: %v\n", err)
		return
	}
	sigRel := args[0] + ".pqcsig"
	if len(args) >= 2 {
		sigRel = args[1]
	}
	sigPath, err := a.SafePath(sigRel)
	if err != nil {
		fmt.Fprintf(w, "invalid sig path: %v\n", err)
		return
	}
	data, err := os.ReadFile(inPath)
	if err != nil {
		fmt.Fprintf(w, "read failed: %v\n", err)
		return
	}
	sigJSON, err := v.SignBytes("file:"+filepath.Base(inPath), data)
	if err != nil {
		fmt.Fprintf(w, "sign failed: %v\n", err)
		return
	}
	if err := os.WriteFile(sigPath, sigJSON, 0600); err != nil {
		fmt.Fprintf(w, "write failed: %v\n", err)
		return
	}
	fmt.Fprintf(w, "signed %s -> %s (hybrid Ed25519 + FIPS 204 ML-DSA)\n", inPath, sigPath)
}

func handleCryptVerifyFile(a *agent.Agent, configDir string, args []string, w io.Writer) {
	if len(args) < 2 {
		fmt.Fprintln(w, "usage: /crypt verify <file> <sig-file>")
		return
	}
	v := crypt.ActiveVault(configDir)
	if v == nil {
		var err error
		v, err = crypt.OpenVault(configDir)
		if err != nil {
			fmt.Fprintf(w, "cannot open PQC vault: %v\n", err)
			return
		}
	}
	inPath, err := a.SafePath(args[0])
	if err != nil {
		fmt.Fprintf(w, "invalid file path: %v\n", err)
		return
	}
	sigPath, err := a.SafePath(args[1])
	if err != nil {
		fmt.Fprintf(w, "invalid signature path: %v\n", err)
		return
	}
	data, err := os.ReadFile(inPath)
	if err != nil {
		fmt.Fprintf(w, "read failed: %v\n", err)
		return
	}
	sigJSON, err := os.ReadFile(sigPath)
	if err != nil {
		fmt.Fprintf(w, "read signature failed: %v\n", err)
		return
	}
	if err := v.VerifyBytes("", data, sigJSON); err != nil {
		fmt.Fprintf(w, "signature verification failed: %v\n", err)
		return
	}
	fmt.Fprintf(w, "OK: valid hybrid Ed25519 + FIPS 204 ML-DSA signature (Key ID %s)\n", v.PublicBundle().KeyID)
}
