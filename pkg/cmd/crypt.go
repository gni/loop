package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"loop/pkg/config"
	"loop/pkg/crypt"
	"loop/pkg/resources"
)

func readStdinLineUnbuffered() (string, error) {
	var buf []byte
	var b [1]byte
	for {
		n, err := os.Stdin.Read(b[:])
		if n > 0 {
			if b[0] == '\n' {
				break
			}
			buf = append(buf, b[0])
		}
		if err != nil {
			if err == io.EOF {
				break
			}
			return "", err
		}
	}
	return strings.TrimRight(string(buf), "\r"), nil
}

func readHiddenSecret(prompt string, out io.Writer) (string, error) {
	if term.IsTerminal(int(os.Stdin.Fd())) {
		fmt.Fprint(out, prompt)
		raw, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(out)
		if err != nil {
			return "", err
		}
		val := string(raw)
		crypt.ZeroBytes(raw)
		return val, nil
	}
	fmt.Fprint(out, prompt)
	return readStdinLineUnbuffered()
}

func readLinePrompt(prompt string, out io.Writer) (string, error) {
	fmt.Fprint(out, prompt)
	line, err := readStdinLineUnbuffered()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

func resolvePassphraseForUnlock(prompt string, out io.Writer) (string, error) {
	envName := strings.TrimSpace(pqcPassphraseEnvFlag)
	if envName == "" {
		envName = "LOOP_PQC_PASSPHRASE"
	}
	if v := os.Getenv(envName); v != "" {
		return v, nil
	}
	return readHiddenSecret(prompt, out)
}

func resolveTOTPForUnlock(out io.Writer) (string, error) {
	if strings.TrimSpace(pqcTOTPFlag) != "" {
		return strings.TrimSpace(pqcTOTPFlag), nil
	}
	if v := strings.TrimSpace(os.Getenv("LOOP_PQC_TOTP")); v != "" {
		return v, nil
	}
	return readLinePrompt("Authenticator TOTP code (or recovery code): ", out)
}

func configFileEnablesPQC(path string) bool {
	if path == "" {
		path = config.DefaultConfigPath()
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var partial struct {
		Crypt struct {
			Enabled bool `json:"enabled"`
		} `json:"crypt"`
	}
	return json.Unmarshal(data, &partial) == nil && partial.Crypt.Enabled
}

func hasAnySealedSensitiveFile(configDir string) bool {
	for _, st := range crypt.SensitiveFileStatuses(configDir) {
		if st.Exists && st.Sealed {
			return true
		}
	}
	return false
}

// prepareStartupPQC unlocks the hybrid PQC vault before config sidecars
// (providers.json, mcp.json, auth.json) are decoded.
func prepareStartupPQC(cmd *cobra.Command, configDir string, noninteractive bool) (func(), error) {
	noop := func() {}
	pqcRequested := pqcFlag || pqcUpperFlag || pqcStrictFlag
	vaultExists := crypt.VaultExists(configDir)
	needsVault := pqcRequested || hasAnySealedSensitiveFile(configDir) || configFileEnablesPQC(configPath)
	if !needsVault {
		return noop, nil
	}
	if !vaultExists {
		if !pqcRequested {
			return noop, nil
		}
		return noop, fmt.Errorf("no PQC vault found in %s; run 'loop crypt init' first to enroll your hybrid PQC keys and authenticator app", configDir)
	}
	v, err := crypt.OpenVault(configDir)
	if err != nil {
		return noop, err
	}
	if noninteractive && os.Getenv(strings.TrimSpace(pqcPassphraseEnvFlag)) == "" && os.Getenv("LOOP_PQC_PASSPHRASE") == "" && !term.IsTerminal(int(os.Stdin.Fd())) {
		return noop, fmt.Errorf("PQC vault requires unlock passphrase (set %s or run interactively)", pqcPassphraseEnvFlag)
	}
	pass, err := resolvePassphraseForUnlock("PQC vault passphrase: ", cmd.ErrOrStderr())
	if err != nil {
		return noop, err
	}
	totpCode := ""
	if v.Status().TOTPEnabled {
		totpCode, err = resolveTOTPForUnlock(cmd.ErrOrStderr())
		if err != nil {
			return noop, err
		}
	}
	if err := v.Unlock(pass, totpCode); err != nil {
		return noop, err
	}
	if _, err := v.ChallengeAuth(); err != nil {
		v.Lock()
		return noop, err
	}
	crypt.RegisterActiveVault(configDir, v)
	return func() {
		crypt.UnregisterActiveVault(configDir)
	}, nil
}

func unlockVaultInteractive(cmd *cobra.Command, configDir string) (*crypt.Vault, error) {
	v, err := crypt.OpenVault(configDir)
	if err != nil {
		return nil, err
	}
	pass, err := resolvePassphraseForUnlock("PQC vault passphrase: ", cmd.ErrOrStderr())
	if err != nil {
		return nil, err
	}
	totpCode := ""
	if v.Status().TOTPEnabled {
		totpCode, err = resolveTOTPForUnlock(cmd.ErrOrStderr())
		if err != nil {
			return nil, err
		}
	}
	if err := v.Unlock(pass, totpCode); err != nil {
		return nil, err
	}
	return v, nil
}

func printEnrollment(w io.Writer, res *crypt.EnrollmentResult) {
	fmt.Fprintf(w, "PQC vault initialized: %s\n", res.VaultPath)
	fmt.Fprintf(w, "  Suite:  %s\n", res.Suite)
	fmt.Fprintf(w, "  Key ID: %s\n", res.KeyID)
	if !res.TOTPEnabled {
		return
	}
	fmt.Fprintln(w, "\nScan this QR code in your authenticator app (Aegis, Ente Auth, 1Password, Bitwarden, Google Authenticator, Authy):")
	fmt.Fprint(w, res.QRText)
	fmt.Fprintf(w, "\nManual setup key (Base32): %s\n", res.SecretBase32)
	fmt.Fprintf(w, "otpauth URI: %s\n", res.OTPAuthURI)
	fmt.Fprintln(w, "\nOne-time recovery codes (store offline in a safe place; shown once):")
	for i, code := range res.RecoveryCodes {
		fmt.Fprintf(w, "  %d. %s\n", i+1, code)
	}
}

func newCryptCommand() *cobra.Command {
	cryptCmd := &cobra.Command{
		Use:   "crypt",
		Short: "Manage post-quantum hybrid cryptography, encrypted vault, and authenticator app",
	}

	var initSuite string
	var initTOTPAlgo string
	var initAccount string
	var initNoTOTP bool
	var initForce bool
	initCmd := &cobra.Command{
		Use:   "init",
		Short: "Initialize a hybrid PQC keystore (ML-KEM + ML-DSA/Ed25519) and enroll an authenticator app",
		RunE: func(cmd *cobra.Command, args []string) error {
			configDir := resources.AgentDirectory(configPath)
			if crypt.VaultExists(configDir) && !initForce {
				return fmt.Errorf("PQC vault already exists at %s (use 'loop crypt rotate' to rotate keys or --force to recreate)", crypt.VaultPath(configDir))
			}
			suite, err := crypt.ParseSuite(initSuite)
			if err != nil {
				return err
			}
			algo, err := crypt.ParseTOTPAlgorithm(initTOTPAlgo)
			if err != nil {
				return err
			}
			pass, err := resolvePassphraseForUnlock("New PQC vault passphrase (min 10 chars): ", cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			if os.Getenv(strings.TrimSpace(pqcPassphraseEnvFlag)) == "" && os.Getenv("LOOP_PQC_PASSPHRASE") == "" {
				confirm, err := readHiddenSecret("Confirm PQC vault passphrase: ", cmd.ErrOrStderr())
				if err != nil {
					return err
				}
				if pass != confirm {
					return fmt.Errorf("passphrases do not match")
				}
			}
			v, enroll, err := crypt.InitVault(configDir, crypt.InitOptions{
				Suite:         suite,
				Passphrase:    pass,
				EnableTOTP:    !initNoTOTP,
				TOTPIssuer:    "loop",
				TOTPAccount:   initAccount,
				TOTPAlgorithm: algo,
			})
			if err != nil {
				return err
			}
			defer v.Lock()

			printEnrollment(cmd.OutOrStdout(), enroll)

			if enroll.TOTPEnabled && term.IsTerminal(int(os.Stdin.Fd())) {
				code, err := readLinePrompt("\nEnter current 6-digit code from your authenticator app to verify enrollment: ", cmd.ErrOrStderr())
				if err != nil {
					return err
				}
				if err := v.VerifyLiveTOTP(code); err != nil {
					return fmt.Errorf("authenticator verification failed (vault created; re-check clock or run 'loop crypt totp verify'): %w", err)
				}
				fmt.Fprintln(cmd.OutOrStdout(), "Authenticator app verified.")
			}

			crypt.RegisterActiveVault(configDir, v)
			defer crypt.UnregisterActiveVault(configDir)

			sealed, sealErr := crypt.SealSensitiveFiles(configDir, v)
			if sealErr != nil {
				return sealErr
			}
			if len(sealed) > 0 {
				fmt.Fprintf(cmd.OutOrStdout(), "PQC-sealed existing sensitive files: %s\n", strings.Join(sealed, ", "))
			}

			if cfg, loadErr := config.LoadConfigContext(cmd.Context(), configPath); loadErr == nil {
				cfg.Crypt.Enabled = true
				cfg.Crypt.Suite = string(suite)
				cfg.Crypt.RequireTOTP = !initNoTOTP
				cfg.Crypt.TOTPAlgorithm = string(algo)
				if saveErr := config.SaveConfigContext(cmd.Context(), configPath, cfg); saveErr != nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "warning: vault ready, but could not update config.json: %v\n", saveErr)
				}
			}
			fmt.Fprintln(cmd.OutOrStdout(), "Run 'loop --pqc' to start with hybrid PQC vault and PQC TLS 1.3.")
			return nil
		},
	}
	initCmd.Flags().StringVar(&initSuite, "suite", string(crypt.SuiteStandard), "PQC suite: standard (MLKEM768-X25519 + ML-DSA-65/Ed25519) or high (MLKEM1024-P384 + ML-DSA-87/Ed25519)")
	initCmd.Flags().StringVar(&initTOTPAlgo, "totp-algo", string(crypt.TOTPAlgoSHA1), "Authenticator TOTP HMAC digest: SHA1, SHA256, or SHA512")
	initCmd.Flags().StringVar(&initAccount, "account", "pqc-vault", "Account label shown in your authenticator app")
	initCmd.Flags().BoolVar(&initNoTOTP, "no-totp", false, "Initialize PQC vault without TOTP authenticator enrollment")
	initCmd.Flags().BoolVar(&initForce, "force", false, "Overwrite an existing PQC vault file")

	statusCmd := &cobra.Command{
		Use:   "status",
		Short: "Verify vault manifest signature and inspect PQC encryption status",
		RunE: func(cmd *cobra.Command, args []string) error {
			configDir := resources.AgentDirectory(configPath)
			w := cmd.OutOrStdout()
			if !crypt.VaultExists(configDir) {
				fmt.Fprintf(w, "PQC vault: not initialized (%s)\n", crypt.VaultPath(configDir))
				fmt.Fprintln(w, "Run 'loop crypt init' to create hybrid ML-KEM + ML-DSA/Ed25519 keys and enroll an authenticator app.")
				return nil
			}
			v, err := crypt.OpenVault(configDir)
			if err != nil {
				return err
			}
			st := v.Status()
			fmt.Fprintf(w, "PQC vault:         %s\n", st.VaultPath)
			fmt.Fprintf(w, "Suite:             %s\n", st.Suite)
			fmt.Fprintf(w, "Key ID:            %s\n", st.KeyID)
			fmt.Fprintf(w, "Manifest sig:      verified (hybrid Ed25519 + FIPS 204 ML-DSA)\n")
			fmt.Fprintf(w, "Key derivation:    %s\n", st.KDFSummary)
			if st.TOTPEnabled {
				fmt.Fprintf(w, "Authenticator:     enabled (TOTP %s, %d recovery codes remaining)\n", st.TOTPAlgorithm, st.RecoveryRemaining)
			} else {
				fmt.Fprintln(w, "Authenticator:     disabled")
			}
			fmt.Fprintln(w, "Sensitive files:")
			for _, f := range crypt.SensitiveFileStatuses(configDir) {
				state := "absent"
				if f.Exists {
					if f.Sealed {
						state = "PQC-sealed (loop-pqc-v1)"
					} else {
						state = "plaintext (run 'loop crypt seal')"
					}
				}
				fmt.Fprintf(w, "  %-16s %s\n", f.Name, state)
			}
			return nil
		},
	}

	sealCmd := &cobra.Command{
		Use:   "seal",
		Short: "Encrypt plaintext auth.json, providers.json, and mcp.json with the PQC vault",
		RunE: func(cmd *cobra.Command, args []string) error {
			configDir := resources.AgentDirectory(configPath)
			v, err := unlockVaultInteractive(cmd, configDir)
			if err != nil {
				return err
			}
			defer v.Lock()
			sealed, err := crypt.SealSensitiveFiles(configDir, v)
			if err != nil {
				return err
			}
			if len(sealed) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "All present sensitive files are already PQC-sealed.")
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "PQC-sealed: %s\n", strings.Join(sealed, ", "))
			return nil
		},
	}

	encryptCmd := &cobra.Command{
		Use:   "encrypt <input-file> [output-file]",
		Short: "Encrypt and hybrid-sign a file using the PQC vault",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			configDir := resources.AgentDirectory(configPath)
			v, err := unlockVaultInteractive(cmd, configDir)
			if err != nil {
				return err
			}
			defer v.Lock()
			inPath := args[0]
			outPath := inPath + ".pqc"
			if len(args) == 2 {
				outPath = args[1]
			}
			plain, err := os.ReadFile(inPath)
			if err != nil {
				return err
			}
			defer crypt.ZeroBytes(plain)
			sealed, err := v.SealBytes("file:"+filepath.Base(inPath), plain)
			if err != nil {
				return err
			}
			if err := os.WriteFile(outPath, sealed, 0600); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Encrypted and signed %s -> %s (%d bytes)\n", inPath, outPath, len(sealed))
			return nil
		},
	}

	decryptCmd := &cobra.Command{
		Use:   "decrypt <input-file> [output-file]",
		Short: "Verify hybrid signatures and decrypt a loop-pqc-v1 file",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			configDir := resources.AgentDirectory(configPath)
			v, err := unlockVaultInteractive(cmd, configDir)
			if err != nil {
				return err
			}
			defer v.Lock()
			data, err := os.ReadFile(args[0])
			if err != nil {
				return err
			}
			plain, err := v.UnsealBytes("", data)
			if err != nil {
				return err
			}
			defer crypt.ZeroBytes(plain)
			if len(args) == 1 || args[1] == "-" {
				_, err = cmd.OutOrStdout().Write(plain)
				return err
			}
			if err := os.WriteFile(args[1], plain, 0600); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Verified and decrypted %s -> %s (%d bytes)\n", args[0], args[1], len(plain))
			return nil
		},
	}

	signCmd := &cobra.Command{
		Use:   "sign <file> [sig-file]",
		Short: "Create a detached hybrid Ed25519 + FIPS 204 ML-DSA signature for a file",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			configDir := resources.AgentDirectory(configPath)
			v, err := unlockVaultInteractive(cmd, configDir)
			if err != nil {
				return err
			}
			defer v.Lock()
			data, err := os.ReadFile(args[0])
			if err != nil {
				return err
			}
			sigJSON, err := v.SignBytes("file:"+filepath.Base(args[0]), data)
			if err != nil {
				return err
			}
			sigPath := args[0] + ".pqcsig"
			if len(args) == 2 {
				sigPath = args[1]
			}
			if err := os.WriteFile(sigPath, sigJSON, 0600); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Signed %s -> %s (hybrid Ed25519 + ML-DSA)\n", args[0], sigPath)
			return nil
		},
	}

	verifyCmd := &cobra.Command{
		Use:   "verify <file> <sig-file>",
		Short: "Verify a detached hybrid Ed25519 + FIPS 204 ML-DSA signature using public keys",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			configDir := resources.AgentDirectory(configPath)
			v, err := crypt.OpenVault(configDir)
			if err != nil {
				return err
			}
			data, err := os.ReadFile(args[0])
			if err != nil {
				return err
			}
			sigJSON, err := os.ReadFile(args[1])
			if err != nil {
				return err
			}
			if err := v.VerifyBytes("", data, sigJSON); err != nil {
				return fmt.Errorf("signature verification failed: %w", err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "OK: valid hybrid Ed25519 + FIPS 204 ML-DSA signature (Key ID %s)\n", v.PublicBundle().KeyID)
			return nil
		},
	}

	var rotateSuite string
	rotateCmd := &cobra.Command{
		Use:   "rotate",
		Short: "Rotate hybrid PQC keypair and re-seal all encrypted sensitive files",
		RunE: func(cmd *cobra.Command, args []string) error {
			configDir := resources.AgentDirectory(configPath)
			v, err := unlockVaultInteractive(cmd, configDir)
			if err != nil {
				return err
			}
			defer v.Lock()

			nextSuite := v.Status().Suite
			if strings.TrimSpace(rotateSuite) != "" {
				nextSuite, err = crypt.ParseSuite(rotateSuite)
				if err != nil {
					return err
				}
			}
			newPass := os.Getenv("LOOP_PQC_NEW_PASSPHRASE")
			if newPass == "" {
				newPass, err = readHiddenSecret("New PQC vault passphrase (min 10 chars): ", cmd.ErrOrStderr())
				if err != nil {
					return err
				}
				confirm, err := readHiddenSecret("Confirm new PQC vault passphrase: ", cmd.ErrOrStderr())
				if err != nil {
					return err
				}
				if newPass != confirm {
					return fmt.Errorf("passphrases do not match")
				}
			}
			var rewrapped []string
			err = v.RotateKeys(newPass, nextSuite, func(oldID, newID *crypt.Identity) error {
				var rwErr error
				rewrapped, rwErr = crypt.RewrapSensitiveFiles(configDir, oldID, newID)
				return rwErr
			})
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Rotated PQC keys to suite=%s key_id=%s\n", v.Status().Suite, v.Status().KeyID)
			if len(rewrapped) > 0 {
				fmt.Fprintf(cmd.OutOrStdout(), "Re-sealed files: %s\n", strings.Join(rewrapped, ", "))
			}
			return nil
		},
	}
	rotateCmd.Flags().StringVar(&rotateSuite, "suite", "", "Target PQC suite (standard or high; defaults to current suite)")

	totpCmd := &cobra.Command{
		Use:   "totp",
		Short: "Manage authenticator app enrollment (qr, verify, reset)",
	}
	totpQRCmd := &cobra.Command{
		Use:   "qr",
		Short: "Display the authenticator app QR code and manual secret",
		RunE: func(cmd *cobra.Command, args []string) error {
			configDir := resources.AgentDirectory(configPath)
			v, err := unlockVaultInteractive(cmd, configDir)
			if err != nil {
				return err
			}
			defer v.Lock()
			uri, b32, qrText, err := v.ExportTOTPEnrollment()
			if err != nil {
				return err
			}
			fmt.Fprint(cmd.OutOrStdout(), qrText)
			fmt.Fprintf(cmd.OutOrStdout(), "\nManual key (Base32): %s\nURI: %s\n", b32, uri)
			return nil
		},
	}
	totpVerifyCmd := &cobra.Command{
		Use:   "verify [code]",
		Short: "Verify a 6-digit authenticator app code",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			configDir := resources.AgentDirectory(configPath)
			v, err := unlockVaultInteractive(cmd, configDir)
			if err != nil {
				return err
			}
			defer v.Lock()
			if len(args) == 1 {
				if err := v.VerifyLiveTOTP(args[0]); err != nil {
					return err
				}
			}
			fmt.Fprintln(cmd.OutOrStdout(), "OK: authenticator app verified.")
			return nil
		},
	}
	var resetAlgo string
	totpResetCmd := &cobra.Command{
		Use:   "reset",
		Short: "Rotate the TOTP secret and generate fresh one-time recovery codes",
		RunE: func(cmd *cobra.Command, args []string) error {
			configDir := resources.AgentDirectory(configPath)
			v, err := unlockVaultInteractive(cmd, configDir)
			if err != nil {
				return err
			}
			defer v.Lock()
			algo, err := crypt.ParseTOTPAlgorithm(resetAlgo)
			if err != nil {
				return err
			}
			res, err := v.ResetTOTP("", "", algo)
			if err != nil {
				return err
			}
			printEnrollment(cmd.OutOrStdout(), res)
			return nil
		},
	}
	totpResetCmd.Flags().StringVar(&resetAlgo, "totp-algo", string(crypt.TOTPAlgoSHA1), "TOTP HMAC digest: SHA1, SHA256, or SHA512")

	totpCmd.AddCommand(totpQRCmd, totpVerifyCmd, totpResetCmd)
	cryptCmd.AddCommand(initCmd, statusCmd, sealCmd, encryptCmd, decryptCmd, signCmd, verifyCmd, rotateCmd, totpCmd)
	return cryptCmd
}

func init() {
	rootCmd.AddCommand(newCryptCommand())
}
