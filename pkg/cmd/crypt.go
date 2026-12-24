package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/crypt"
	"github.com/gni/loop/pkg/resources"
	"github.com/gni/loop/pkg/storage"
)

const maxPassphraseLineBytes = 4096

func readStdinLineUnbuffered() (string, error) {
	// Read byte-by-byte so a piped confirmation line is never over-buffered and discarded.
	var buf []byte
	var b [1]byte
	for {
		n, err := os.Stdin.Read(b[:])
		if n > 0 {
			if b[0] == '\n' {
				break
			}
			if len(buf) >= maxPassphraseLineBytes {
				return "", fmt.Errorf("passphrase input exceeds %d bytes", maxPassphraseLineBytes)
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

func passphraseEnvName() string {
	if name := strings.TrimSpace(pqcPassphraseEnvFlag); name != "" {
		return name
	}
	return "LOOP_PQC_PASSPHRASE"
}

func passphraseFromEnv() string {
	return os.Getenv(passphraseEnvName())
}

func resolvePassphraseForUnlock(prompt string, out io.Writer) (string, error) {
	if v := passphraseFromEnv(); v != "" {
		return v, nil
	}
	return readHiddenSecret(prompt, out)
}

func configFileEnablesPQC(path string) bool {
	if path == "" {
		path = config.DefaultConfigPath()
	}
	data, err := storage.ReadFile(path, 8<<20)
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

func hasAnySealedSensitiveFile(configDir string, stderr io.Writer) bool {
	sealed := false
	for _, st := range crypt.SensitiveFileStatuses(configDir) {
		if st.Err != nil && stderr != nil {
			fmt.Fprintf(stderr, "warning: could not inspect %s: %v\n", st.Name, st.Err)
			continue
		}
		if st.Exists && st.Sealed {
			sealed = true
		}
	}
	return sealed
}

// prepareStartupPQC unlocks the hybrid PQC vault before config sidecars
// (providers.json, mcp.json, auth.json) are decoded.
func prepareStartupPQC(cmd *cobra.Command, configDir string, noninteractive bool) (func(), error) {
	noop := func() {}
	pqcRequested := pqcFlag || pqcUpperFlag || pqcStrictFlag
	vaultExists := crypt.VaultExists(configDir)
	needsVault := pqcRequested || hasAnySealedSensitiveFile(configDir, cmd.ErrOrStderr()) || configFileEnablesPQC(configPath)
	if !needsVault {
		return noop, nil
	}
	if !vaultExists {
		if !pqcRequested {
			return noop, nil
		}
		return noop, fmt.Errorf("no PQC vault found in %s; run 'loop crypt init' first to generate hybrid PQC keys", configDir)
	}
	v, err := crypt.OpenVault(configDir)
	if err != nil {
		return noop, err
	}
	if noninteractive && passphraseFromEnv() == "" && !term.IsTerminal(int(os.Stdin.Fd())) {
		return noop, fmt.Errorf("PQC vault requires unlock passphrase (set %s or run interactively)", passphraseEnvName())
	}
	pass, err := resolvePassphraseForUnlock("PQC vault passphrase: ", cmd.ErrOrStderr())
	if err != nil {
		return noop, err
	}
	if err := v.Unlock(pass); err != nil {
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
	if err := v.Unlock(pass); err != nil {
		return nil, err
	}
	return v, nil
}

func newCryptCommand() *cobra.Command {
	cryptCmd := &cobra.Command{
		Use:   "crypt",
		Short: "Manage post-quantum hybrid cryptography and encrypted vault",
	}

	var initSuite string
	var initForce bool
	initCmd := &cobra.Command{
		Use:   "init",
		Short: "Initialize a hybrid PQC keystore (ML-KEM + ML-DSA/Ed25519)",
		RunE: func(cmd *cobra.Command, args []string) error {
			configDir := resources.AgentDirectory(configPath)
			if crypt.VaultExists(configDir) && !initForce {
				return fmt.Errorf("PQC vault already exists at %s (use 'loop crypt rotate' to rotate keys or --force to recreate)", crypt.VaultPath(configDir))
			}
			suite, err := crypt.ParseSuite(initSuite)
			if err != nil {
				return err
			}
			pass, err := resolvePassphraseForUnlock("New PQC vault passphrase (min 10 chars): ", cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			if passphraseFromEnv() == "" {
				confirm, err := readHiddenSecret("Confirm PQC vault passphrase: ", cmd.ErrOrStderr())
				if err != nil {
					return err
				}
				if pass != confirm {
					return fmt.Errorf("passphrases do not match")
				}
			}
			v, err := crypt.InitVault(configDir, crypt.InitOptions{
				Suite:      suite,
				Passphrase: pass,
			})
			if err != nil {
				return err
			}
			defer v.Lock()

			st := v.Status()
			fmt.Fprintf(cmd.OutOrStdout(), "PQC vault initialized: %s\n  Suite:  %s\n  Key ID: %s\n", st.VaultPath, st.Suite, st.KeyID)

			crypt.RegisterActiveVault(configDir, v)
			defer crypt.UnregisterActiveVault(configDir)

			sealed, sealErr := crypt.SealSensitiveFiles(configDir, v)
			if sealErr != nil {
				return sealErr
			}
			if len(sealed) > 0 {
				fmt.Fprintf(cmd.OutOrStdout(), "PQC-sealed existing sensitive files: %s\n", strings.Join(sealed, ", "))
			}

			if cfg, loadErr := config.LoadConfigContext(cmd.Context(), configPath); loadErr != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: vault ready, but could not load config.json: %v\n", loadErr)
			} else {
				cfg.Crypt.Enabled = true
				cfg.Crypt.Suite = string(suite)
				if saveErr := config.SaveConfigContext(cmd.Context(), configPath, cfg); saveErr != nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "warning: vault ready, but could not update config.json: %v\n", saveErr)
				}
			}
			fmt.Fprintln(cmd.OutOrStdout(), "Run 'loop --pqc' to start with hybrid PQC vault and PQC TLS 1.3.")
			return nil
		},
	}
	initCmd.Flags().StringVar(&initSuite, "suite", string(crypt.SuiteStandard), "PQC suite: standard (MLKEM768-X25519 + ML-DSA-65/Ed25519) or high (MLKEM1024-P384 + ML-DSA-87/Ed25519)")
	initCmd.Flags().BoolVar(&initForce, "force", false, "Overwrite an existing PQC vault file")

	statusCmd := &cobra.Command{
		Use:   "status",
		Short: "Verify vault manifest signature and inspect PQC encryption status",
		RunE: func(cmd *cobra.Command, args []string) error {
			configDir := resources.AgentDirectory(configPath)
			w := cmd.OutOrStdout()
			if !crypt.VaultExists(configDir) {
				fmt.Fprintf(w, "PQC vault: not initialized (%s)\n", crypt.VaultPath(configDir))
				fmt.Fprintln(w, "Run 'loop crypt init' to create hybrid ML-KEM + ML-DSA/Ed25519 keys.")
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
			fmt.Fprintln(w, "Sensitive files:")
			for _, f := range crypt.SensitiveFileStatuses(configDir) {
				state := "absent"
				if f.Err != nil {
					state = fmt.Sprintf("ERROR (%v)", f.Err)
				} else if f.Exists {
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

	cryptCmd.AddCommand(initCmd, statusCmd, sealCmd, rotateCmd)
	return cryptCmd
}

func init() {
	rootCmd.AddCommand(newCryptCommand())
}
