package cmd

import (
	"fmt"
	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/diagnostics"
	"github.com/spf13/cobra"
)

func init() {
	offline := false
	command := &cobra.Command{Use: "doctor", Short: "Check configuration, endpoint, authentication and local tools", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		workspace, err := config.CanonicalWorkspace(".")
		if err != nil {
			return err
		}
		cfg, err := config.LoadWorkspaceConfigContext(cmd.Context(), configPath, workspace, resolveWorkspaceTrust(cmd, workspace))
		if err != nil {
			return err
		}
		applyFlagOverrides(cmd, cfg)
		out := cmd.OutOrStdout()
		fmt.Fprintln(out, "Loop health check")
		report := diagnostics.RunWithProgress(cmd.Context(), cfg, configPath, workspace, offline, func(c diagnostics.Check) {
			diagnostics.WriteCheck(out, c)
		})
		if report.Failed() {
			return fmt.Errorf("doctor found issues that need attention")
		}
		return nil
	}}
	command.Flags().BoolVar(&offline, "offline", false, "Check local settings without contacting the provider")
	rootCmd.AddCommand(command)
}
