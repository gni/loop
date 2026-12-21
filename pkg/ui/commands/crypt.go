package commands

import (
	"fmt"
	"io"
	"strings"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/crypt"
	"github.com/gni/loop/pkg/resources"
	"github.com/gni/loop/pkg/ui/style"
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
		digest := bundle.DigestSHA3
		if len(digest) > 16 {
			digest = style.TruncateRunes(digest, 16)
		}
		fmt.Fprintf(w, "OK: hybrid PQC challenge-response verified (suite=%s key_id=%s digest=%s)\n",
			bundle.Suite, bundle.KeyID, digest)
	default:
		fmt.Fprintln(w, "usage: /crypt [status | auth | seal | lock]")
	}
}

func renderCryptStatus(a *agent.Agent, configDir string, w io.Writer) {
	cfgEnabled := false
	strictTLS := false
	cfgSuite := string(crypt.SuiteStandard)
	encryptSessions := false
	if cfg, err := a.Configuration(); err == nil && cfg != nil {
		cfgEnabled = cfg.Crypt.Enabled
		strictTLS = cfg.Crypt.StrictTLS
		if cfg.Crypt.Suite != "" {
			cfgSuite = cfg.Crypt.Suite
		}
		encryptSessions = cfg.Crypt.EncryptSessions
	} else if err != nil {
		fmt.Fprintf(w, "warning: could not read active configuration: %v\n", err)
	}

	fmt.Fprintf(w, "PQC mode:          %s (suite=%s, strict_tls=%v, encrypt_sessions=%v)\n",
		onOffLabel(cfgEnabled), cfgSuite, strictTLS, encryptSessions)

	if !crypt.VaultExists(configDir) {
		fmt.Fprintf(w, "PQC vault:         not initialized (%s)\n", crypt.VaultPath(configDir))
		fmt.Fprintln(w, "  run 'loop crypt init' in your shell to generate ML-KEM + ML-DSA/Ed25519 keys.")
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
		}
	}

	fmt.Fprintln(w, "Sensitive files:")
	for _, f := range crypt.SensitiveFileStatuses(configDir) {
		state := "absent"
		if f.Err != nil {
			state = fmt.Sprintf("ERROR (%v)", f.Err)
		} else if f.Exists {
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
	fmt.Fprintln(w, "commands: /crypt status | /crypt auth | /crypt seal | /crypt lock")
}
