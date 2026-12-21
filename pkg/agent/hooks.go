package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/process"
)

func (a *Agent) executeHookScript(script string, payload any) (string, string, error) {
	if !a.IsShellExecutionAllowed() {
		return "", "", fmt.Errorf("executable hooks require a trusted workspace")
	}
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return "", "", err
	}
	timeout := 15 * time.Second
	if a.Config != nil && a.Config.ExtensionTimeout > 0 {
		timeout = time.Duration(a.Config.ExtensionTimeout) * time.Second
	}
	environment := process.FilteredEnv(a.GetExecutionEnv())
	shellExec, shellArgs, _ := process.ShellCommandArgs(script)
	result, err := process.Run(a.Context(), process.Options{Executable: shellExec, Arguments: shellArgs, Directory: a.GetWorkspaceRoot(), Environment: environment, Input: bytes.NewReader(payloadBytes), Timeout: timeout})
	return result.Stdout, result.Stderr, err
}

func (a *Agent) runBeforeToolHook(tc db.ToolCall) (bool, string) {
	if a == nil || a.Config == nil || a.Config.BeforeToolHook == "" {
		return true, ""
	}
	payload := map[string]string{
		"tool_call_id": tc.ID,
		"name":         tc.Function.Name,
		"arguments":    tc.Function.Arguments,
	}
	stdout, stderr, err := a.executeHookScript(a.Config.BeforeToolHook, payload)
	if err != nil {
		return false, hookFailureReason(stdout, stderr, err)
	}
	return true, ""
}

func (a *Agent) runAfterToolHook(tc db.ToolCall, output string, toolErr error) (string, error) {
	if a == nil || a.Config == nil || a.Config.AfterToolHook == "" {
		return output, toolErr
	}
	errStr := ""
	if toolErr != nil {
		errStr = toolErr.Error()
	}
	payload := map[string]any{
		"tool_call_id": tc.ID,
		"name":         tc.Function.Name,
		"arguments":    tc.Function.Arguments,
		"output":       output,
		"error":        errStr,
	}
	stdout, stderr, err := a.executeHookScript(a.Config.AfterToolHook, payload)
	if err != nil {
		if reason := hookFailureReason(stdout, stderr, err); reason != err.Error() {
			err = fmt.Errorf("%s: %w", reason, err)
		}
		return output, errors.Join(toolErr, fmt.Errorf("after_tool_hook failed after tool execution; effects have not been undone: %w", err))
	}
	if stdout != "" {
		return stdout, toolErr
	}
	return output, toolErr
}

// Scripts commonly explain a rejection on stdout rather than stderr.
func hookFailureReason(stdout, stderr string, err error) string {
	if reason := strings.TrimSpace(stderr); reason != "" {
		return reason
	}
	if reason := strings.TrimSpace(stdout); reason != "" {
		return reason
	}
	return err.Error()
}
