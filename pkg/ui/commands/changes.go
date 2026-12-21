package commands

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/process"
	"github.com/gni/loop/pkg/ui/render"
	"github.com/gni/loop/pkg/ui/style"
)

func handleChangesCommand(ctx context.Context, a *agent.Agent, showDiff bool, w io.Writer, theme style.UITheme) {
	if ctx.Err() != nil {
		return
	}
	fmt.Fprintln(w, style.NewStyle().Foreground(theme.Primary).Bold(true).Render("Git working tree"))
	args := []string{"status", "--short", "--untracked-files=normal"}
	if showDiff {
		args = []string{"diff", "--no-ext-diff", "--no-textconv", "HEAD", "--"}
	}
	result, err := process.Run(ctx, process.Options{Executable: "git", Arguments: args, Directory: a.WorkspaceRoot, Timeout: 3 * time.Second, OutputLimit: 256 << 10})
	if err != nil && showDiff && strings.Contains(result.Stderr, "HEAD") {
		result, err = process.Run(ctx, process.Options{Executable: "git", Arguments: []string{"diff", "--no-ext-diff", "--no-textconv", "--cached", "--"}, Directory: a.WorkspaceRoot, Timeout: 3 * time.Second, OutputLimit: 256 << 10})
		if err == nil {
			unstaged, unstagedErr := process.Run(ctx, process.Options{Executable: "git", Arguments: []string{"diff", "--no-ext-diff", "--no-textconv", "--"}, Directory: a.WorkspaceRoot, Timeout: 3 * time.Second, OutputLimit: 256 << 10})
			result.Stdout += unstaged.Stdout
			if unstagedErr != nil {
				if result.Stdout == "" {
					err = unstagedErr
				} else if ctx.Err() == nil {
					fmt.Fprintf(w, "  warning: unstaged diff unavailable: %v\n", unstagedErr)
				}
			}
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		fmt.Fprintln(w, "  Git view unavailable.")
		return
	}
	if result.Stdout == "" {
		fmt.Fprintln(w, "  No Git changes.")
		return
	}
	fmt.Fprintln(w, render.SanitizeTerminalText(result.Stdout))
	if !showDiff {
		fmt.Fprintln(w, "  /changes diff - show patches")
	}
}
