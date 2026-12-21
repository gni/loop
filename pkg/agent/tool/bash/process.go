package bash

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/gni/loop/pkg/process"
)

// NewCommand builds a shell command with a filtered host environment and
// unbuffered child output where available.
func NewCommand(command string) *exec.Cmd {
	return newCommand(context.Background(), false, command)
}

// NewCommandContext builds a shell command bound to ctx so process-group
// cancellation is wired automatically by process.SetupProcessGroup.
func NewCommandContext(ctx context.Context, command string) *exec.Cmd {
	if ctx == nil {
		ctx = context.Background()
	}
	return newCommand(ctx, true, command)
}

func newCommand(ctx context.Context, withContext bool, command string) *exec.Cmd {
	executable, args, shell := process.ShellCommandArgs(command)
	if shell.IsPOSIX {
		if stdbuf, err := exec.LookPath("stdbuf"); err == nil {
			wrapped := make([]string, 0, 2+1+len(args))
			wrapped = append(wrapped, "-o0", "-e0", executable)
			wrapped = append(wrapped, args...)
			executable = stdbuf
			args = wrapped
		}
	}
	var cmd *exec.Cmd
	if withContext {
		cmd = exec.CommandContext(ctx, executable, args...)
	} else {
		cmd = exec.Command(executable, args...)
	}
	cmd.Env = process.FilteredEnv(map[string]string{
		"GIT_TERMINAL_PROMPT": "0",
		"GCM_INTERACTIVE":     "never",
		"DEBIAN_FRONTEND":     "noninteractive",
		"LC_ALL":              "C",
		"LANG":                "C.UTF-8",
		"PYTHONUNBUFFERED":    "1",
	})
	process.SetupProcessGroup(cmd)
	return cmd
}

// ShellQuote protects paths with spaces, quotes, or shell metacharacters.
func ShellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

// FormatExitErrorWithTimeout formats an execution failure using the configured timeout.
func FormatExitErrorWithTimeout(err error, timeoutCtx context.Context, timeout time.Duration) string {
	if timeoutCtx.Err() == context.DeadlineExceeded {
		secs := max(1, int(timeout.Seconds()))
		return fmt.Sprintf("command timed out after %d seconds. If this is a server or long-running process, use 'background: true'", secs)
	} else if timeoutCtx.Err() == context.Canceled {
		return "command cancelled by user"
	}

	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return fmt.Sprintf("command failed: %v", err)
	}

	exitCode := exitErr.ExitCode()
	if diag := extractSignalDiagnostic(exitErr); diag != "" {
		return diag
	}

	switch exitCode {
	case 127:
		return "command not found: exit status 127"
	case 126:
		return "command cannot execute: exit status 126 (permission denied)"
	default:
		return fmt.Sprintf("command failed: exit status %d", exitCode)
	}
}
