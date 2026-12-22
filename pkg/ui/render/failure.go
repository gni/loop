package render

import (
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/gni/loop/pkg/domain/diagnostic"
	"github.com/gni/loop/pkg/ui/render/markdown"
	"github.com/gni/loop/pkg/ui/render/scrollback"
	"github.com/gni/loop/pkg/ui/style"
)

var failureHTTPStatus = regexp.MustCompile(`\b(?:http(?: status(?: code)?)?|status(?: code)?)[\s:=]+(401|403|429|500|502|503|504)\b`)

var providerStatusAdvice = map[string]string{
	"401": "Check provider credentials with /doctor or sign in again.",
	"403": "Check provider credentials with /doctor or sign in again.",
	"429": "Wait briefly, then retry the request.",
	"500": "The provider returned an internal server error (HTTP 500). Check the server logs or retry shortly.",
	"502": "The upstream server or proxy returned HTTP 502 (Bad Gateway). Check that the backend server is running, then retry.",
	"503": "The server is temporarily unavailable (HTTP 503). Wait briefly and retry, or check endpoint health with /doctor.",
	"504": "The upstream gateway timed out (HTTP 504). Check backend responsiveness or increase timeout before retrying.",
}

func hasDiagnosticCode(lower string, codes ...diagnostic.Code) bool {
	for _, code := range codes {
		if strings.Contains(lower, "recovery ["+string(code)+"]") || strings.Contains(lower, "["+string(code)+"]") {
			return true
		}
	}
	return false
}

type adviceRule struct {
	providerOnly bool
	terms        []string
	advice       string
}

var commonAdviceRules = []adviceRule{
	{terms: []string{"context canceled", "context cancelled", "aborted by user"}, advice: "The operation was stopped. You can continue when ready."},
	{providerOnly: true, terms: []string{"unauthorized", "credentials"}, advice: providerStatusAdvice["401"]},
	{providerOnly: true, terms: []string{"bad gateway"}, advice: providerStatusAdvice["502"]},
	{providerOnly: true, terms: []string{"service unavailable"}, advice: providerStatusAdvice["503"]},
	{providerOnly: true, terms: []string{"gateway timeout"}, advice: providerStatusAdvice["504"]},
	{providerOnly: true, terms: []string{"connection refused", "no such host", "dial tcp"}, advice: "Check that the server is running, then use /doctor to verify the endpoint."},
	{providerOnly: true, terms: []string{"certificate", "tls"}, advice: "Check the provider address and certificate settings with /doctor."},
	{providerOnly: true, terms: []string{"rate limit"}, advice: providerStatusAdvice["429"]},
}

func containsAny(text string, terms []string) bool {
	for _, term := range terms {
		if strings.Contains(text, term) {
			return true
		}
	}
	return false
}

// Tool output can contain arbitrary source, paths, and subprocess diagnostics.
// Provider-specific advice belongs only to failures outside a tool result.
func failureAdvice(message, toolName string) string {
	lower := strings.ToLower(message)
	providerFailure := toolName == ""
	fileOperation := toolName == "edit" || toolName == "write" || toolName == "read"
	if providerFailure {
		if match := failureHTTPStatus.FindStringSubmatch(lower); match != nil {
			if advice, ok := providerStatusAdvice[match[1]]; ok {
				return advice
			}
		}
	}
	if toolName == "subagent" {
		switch {
		case strings.Contains(lower, "task token budget exhausted"):
			return "Omit max_tokens (it is a cumulative input+tools+output budget across all steps, not completion length) or set it above the reported requirement."
		case strings.Contains(lower, "reasoning step budget reached"):
			return "Omit max_steps or increase it so the subagent has enough LLM turns to finish after calling tools."
		}
	}
	if strings.Contains(lower, "task token budget exhausted") {
		return "The task reached its token budget. Review the remaining work and budget before continuing."
	}
	for _, rule := range commonAdviceRules {
		if (!rule.providerOnly || providerFailure) && containsAny(lower, rule.terms) {
			return rule.advice
		}
	}
	switch {
	case strings.Contains(lower, "timed out"), strings.Contains(lower, "deadline exceeded"):
		if !providerFailure {
			return "The tool timed out and may already have made changes. Inspect its output and current state before retrying."
		}
		return "Check server availability; increase the timeout if the server needs more time."
	case strings.Contains(lower, "inference request budget exhausted"):
		return "The inference retry limit was reached. Review the reported failure before retrying."
	case fileOperation && (hasDiagnosticCode(lower, diagnostic.InvalidArguments) || containsAny(lower, []string{"invalid edit arguments", "invalid write arguments", "invalid json tool arguments", "missing required argument:", "oldtext must be", "newtext must be"}) || strings.HasPrefix(lower, "tool \""+toolName+"\" arguments:")):
		switch toolName {
		case "edit":
			return "Correct the edit arguments: provide a path, nonempty oldText, and explicit newText; an empty newText deletes text."
		case "write":
			return "Correct the write arguments: provide a path and explicit content; an empty content string clears the file."
		default:
			return "Correct the read arguments: provide a path and use nonnegative integers for offset and limit."
		}
	case fileOperation && (hasDiagnosticCode(lower, diagnostic.SyntaxInvalid) || strings.Contains(lower, "syntax rejected before saving")):
		return "The candidate was not saved. Correct the replacement syntax before retrying."
	case fileOperation && (hasDiagnosticCode(lower, diagnostic.ReadRequired, diagnostic.RevisionChanged) || containsAny(lower, []string{"file has not been read", "changed since your last read", "modified on disk since your last read"})):
		return "Read the current file before retrying the requested change."
	case toolName == "edit" && (hasDiagnosticCode(lower, diagnostic.AmbiguousEdit) || strings.Contains(lower, "oldtext is not unique")):
		return "Include surrounding lines in oldText so it identifies exactly one occurrence."
	case toolName == "edit" && (hasDiagnosticCode(lower, diagnostic.EditNotFound) || containsAny(lower, []string{"oldtext was not found", "not found in file"})):
		return "Read the affected lines and retry with an exact, unique match."
	case strings.Contains(lower, "permission denied"):
		return "Check the file permissions and workspace access."
	case toolName == "bash" && containsAny(lower, []string{"command not found", "executable file not found", "exit status 127", "[command exit code: 127]"}):
		return "Check the command name, PATH, and the project's installed dependencies, then retry."
	case (toolName == "get_task_status" || toolName == "stop_task") && containsAny(lower, []string{"not found", "no task"}):
		return "Check the background task list or events for a valid task ID."
	case strings.HasPrefix(lower, "not executed: earlier tool "):
		return ""
	case strings.Contains(lower, "\" is disabled"):
		return "Enable it with /tools or /config, or continue without this tool."
	case strings.Contains(lower, "was not exposed for this step"):
		return "Use /tools or set tool_exposure=full if this tool should always be available."
	case containsAny(lower, []string{"not found", "no such file"}):
		return "Check the path or identifier and try again."
	default:
		return "Review the reported error and correct its cause before retrying."
	}
}

// SanitizeTerminalText removes cursor-moving and other control sequences from
// untrusted text before it enters the terminal renderer.
func SanitizeTerminalText(input string) string {
	return style.SanitizeTerminalText(input)
}

// RenderFailure keeps diagnostic details available through history expansion.
func RenderFailure(w io.Writer, message string, collapse bool, theme style.UITheme) {
	renderFailure(w, message, "", collapse, theme)
}

func renderFailure(w io.Writer, message, toolName string, collapse bool, theme style.UITheme) {
	message = strings.TrimSpace(SanitizeTerminalText(message))
	if message == "" {
		message = "The operation failed without a diagnostic."
	}
	width := max(1, markdown.RenderWidth(w)-4)
	firstRaw, rest, hasRest := strings.Cut(message, "\n")
	errStyle := style.NewStyle().Foreground(theme.Error).Bold(true)
	if collapse {
		first := style.TruncateCells(firstRaw, width)
		fmt.Fprintln(w, errStyle.Render("✗ "+first))
	} else {
		for i, row := range scrollback.ChatHistoryRows(firstRaw, width) {
			if i == 0 {
				fmt.Fprintln(w, errStyle.Render("✗ "+row))
			} else {
				fmt.Fprintln(w, errStyle.Render("  "+row))
			}
		}
	}
	if collapse {
		if advice := failureAdvice(message, toolName); advice != "" {
			for _, row := range scrollback.ChatHistoryRows("Next: "+advice, width) {
				fmt.Fprintln(w, "  "+style.NewStyle().Foreground(theme.TextMuted).Render(row))
			}
		}
		fmt.Fprintln(w, style.NewStyle().Foreground(theme.TextMuted).Italic(true).Render("  ⋮ details hidden"))
		return
	}
	rest = strings.TrimSpace(rest)
	if hasRest && rest != "" {
		for _, row := range scrollback.ChatHistoryRows(rest, width) {
			fmt.Fprintln(w, "  "+row)
		}
	}
	if advice := failureAdvice(message, toolName); advice != "" {
		for _, row := range scrollback.ChatHistoryRows("Next: "+advice, width) {
			fmt.Fprintln(w, "  "+style.NewStyle().Foreground(theme.TextMuted).Render(row))
		}
	}
}
