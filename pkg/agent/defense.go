package agent

import (
	"errors"
	"fmt"
	"strings"

	"github.com/gni/loop/pkg/agent/tool"
	"github.com/gni/loop/pkg/domain/diagnostic"
)

var diagnosticHints = map[diagnostic.Code]string{
	diagnostic.AmbiguousEdit:    "Include more surrounding lines in oldText.",
	diagnostic.EditNotFound:     "Re-read the file and copy exact unique lines for oldText.",
	diagnostic.MissingPath:      "Verify the path with find_files or list_directory.",
	diagnostic.ReadRequired:     "Read the current file before retrying.",
	diagnostic.RevisionChanged:  "Read the current file before retrying.",
	diagnostic.PermissionDenied: "Use a path inside the workspace with valid permissions.",
	diagnostic.SyntaxInvalid:    "Fix the syntax error before retrying.",
	diagnostic.InvalidArguments: "Check the required arguments in the tool schema.",
}

// FormatDefensiveError turns tool errors into concise, actionable error messages.
func FormatDefensiveError(toolName string, err error) string {
	if err == nil {
		return ""
	}
	errStr := err.Error()
	if isRepetitionError(err) || toolName == "todo" {
		return errStr
	}
	if strings.HasPrefix(toolName, "mcp__") || strings.HasPrefix(toolName, "plugin__") || toolName == "read_mcp_resource" ||
		toolName == "list_mcp_resources" || toolName == "list_mcp_resource_templates" {
		return fmt.Sprintf("error [%s]: %s", toolName, errStr)
	}

	var hint string
	var diagErr *diagnostic.Error
	if errors.As(err, &diagErr) {
		hint = diagnosticHints[diagErr.Code]
	}
	lowerErr := strings.ToLower(errStr)
	if hint == "" {
		switch {
		case strings.Contains(lowerErr, "loop detected") || strings.Contains(lowerErr, "agent halted"):
			hint = "Try a different approach instead of repeating this call."
		case strings.Contains(lowerErr, "not unique"):
			hint = "Include more surrounding lines in oldText."
		case (strings.Contains(lowerErr, "oldtext") && strings.Contains(lowerErr, "not found")) ||
			strings.Contains(lowerErr, "targetcontent not found"):
			hint = "Re-read the file and copy exact unique lines for oldText."
		case (toolName == "get_task_status" || toolName == "stop_task") &&
			(strings.Contains(lowerErr, "not found") || strings.Contains(lowerErr, "no task")):
			hint = "Check <background_tasks> for valid task IDs."
		case strings.Contains(lowerErr, "not found") || strings.Contains(lowerErr, "no such file"):
			hint = "Verify the path with find_files or list_directory."
		case strings.Contains(lowerErr, "escapes workspace") || strings.Contains(lowerErr, "outside workspace root"):
			hint = "Use a path inside the workspace."
		case strings.HasPrefix(lowerErr, "unknown tool:"):
			hint = "Use only declared tool names from the current tool schema."
		}
	}

	if hint != "" && !strings.Contains(lowerErr, strings.ToLower(hint)) && !strings.Contains(lowerErr, "closest match near line") {
		return fmt.Sprintf("error [%s]: %s (%s)", toolName, errStr, hint)
	}
	return fmt.Sprintf("error [%s]: %s", toolName, errStr)
}

// FormatToolExecutionFailure preserves diagnostics while keeping recovery hints brief.
func FormatToolExecutionFailure(toolName, output string, err error, hints ...*diagnostic.Recovery) string {
	if err == nil {
		return strings.TrimRight(output, "\r\n")
	}
	diag := strings.Trim(output, "\r\n")
	var recovery *diagnostic.Recovery
	if len(hints) > 0 {
		recovery = hints[0]
	} else {
		recovery = tool.RecoveryFor("", err)
	}
	if recovery != nil {
		if diag == "" {
			diag = err.Error()
		} else if diag != err.Error() {
			diag += "\n" + err.Error()
		}
		diag += fmt.Sprintf("\n[%s] %s", recovery.Code, recovery.Instruction)
		if recovery.Tool != "" {
			diag += fmt.Sprintf(" Next: %s %s", recovery.Tool, recovery.Arguments)
		}
		return diag
	}
	if toolName == "bash" {
		if diag != "" {
			if strings.TrimSpace(diag) == strings.TrimSpace(err.Error()) ||
				strings.Contains(diag, "exit status") || strings.Contains(diag, "exit code") || strings.Contains(diag, "command timed out") {
				return diag
			}
			if !strings.HasPrefix(strings.ToLower(diag), "[command failed") && !strings.HasPrefix(strings.ToLower(diag), "command failed") && !strings.HasPrefix(diag, "Error:") {
				return fmt.Sprintf("command failed: %s\n%s", strings.TrimPrefix(err.Error(), "command failed: "), diag)
			}
			return diag
		}
		return fmt.Sprintf("command failed: %s", err.Error())
	}
	alert := FormatDefensiveError(toolName, err)
	if strings.TrimSpace(diag) == "" || strings.TrimSpace(diag) == strings.TrimSpace(err.Error()) {
		return alert
	}
	return diag + "\n" + alert
}
