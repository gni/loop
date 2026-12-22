package render

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	filetool "github.com/gni/loop/pkg/agent/tool/file"
	"github.com/gni/loop/pkg/domain/evidence"
	domaintool "github.com/gni/loop/pkg/domain/tool"
	"github.com/gni/loop/pkg/ui/render/markdown"
	"github.com/gni/loop/pkg/ui/render/syntax"
	"github.com/gni/loop/pkg/ui/style"
)

type ToolRenderStatus uint8

const (
	ToolStatusPending ToolRenderStatus = iota
	ToolStatusSuccess
	ToolStatusError
)

func RepairArgsJSON(js string) string {
	return domaintool.RepairJSON(js)
}

func RenderToolHeader(w io.Writer, theme style.UITheme, toolName string, argsJSON string) {
	RenderToolHeaderStyled(w, theme, toolName, argsJSON, true)
}

func RenderToolHeaderStyled(w io.Writer, theme style.UITheme, toolName string, argsJSON string, bashSyntaxColor bool) {
	RenderToolHeaderWithOptions(w, theme, toolName, argsJSON, bashSyntaxColor, false)
}

func RenderToolHeaderWithOptions(w io.Writer, theme style.UITheme, toolName string, argsJSON string, bashSyntaxColor, collapse bool) {
	toolName = domaintool.NormalizeName(toolName)
	symbol := RenderToolSymbol(toolName, ToolStatusPending, theme)
	pathVal := ExtractToolTarget(toolName, argsJSON)
	if toolName == "ask_user" {
		pathVal = ""
	}
	if pathVal == "" && IsCommandLikeTool(toolName) && strings.TrimSpace(argsJSON) != "" && strings.TrimSpace(argsJSON) != "{}" {
		pathVal = strings.TrimSpace(argsJSON)
	}
	if toolName == "bash" || IsCommandLikeTool(toolName) {
		fmt.Fprintln(w, FormatBashCommandLineWithOptions(symbol, pathVal, theme, bashSyntaxColor, collapse))
		return
	}
	fmt.Fprintln(w, FormatToolTitleForWidth(symbol, toolName, pathVal, theme, markdown.RenderWidth(w)))
}

func isCodeContentTool(toolName string) bool {
	toolName = domaintool.NormalizeName(toolName)
	if strings.Contains(toolName, "edit") || strings.Contains(toolName, "replace") {
		return false
	}
	return toolName == "read" || toolName == "write" ||
		strings.Contains(toolName, "read") ||
		strings.Contains(toolName, "write") ||
		strings.Contains(toolName, "view") ||
		strings.Contains(toolName, "content") ||
		strings.Contains(toolName, "file")
}

func highlightToolBody(body, toolName, argsJSON string, isJSON, bodyWasStreamed bool, theme style.UITheme) string {
	toolName = domaintool.NormalizeName(toolName)
	lang := "plaintext"
	if isJSON {
		lang = "json"
	} else if toolName == "bash" {
		lang = syntax.ShellOutputLanguage(ExtractToolTarget(toolName, argsJSON), body)
	} else {
		if filePath := ExtractToolTarget(toolName, argsJSON); filePath != "" {
			lang = filePath
		}

		if IsWriteLikeTool(toolName) && !bodyWasStreamed && argsJSON != "" {
			if extracted, ok := filetool.ExtractFileContent(argsJSON); ok {
				body = extracted
			} else {
				body = argsJSON
				lang = "json"
			}
		}
	}
	if style.IsSyntaxDisabled(theme.ChromaStyle) {
		return body
	}

	lang = syntax.ResolveSyntaxLanguage(lang, body)
	var codeBuf bytes.Buffer
	if err := syntax.Highlight(&codeBuf, body, lang, theme.ChromaStyle); err == nil && codeBuf.Len() > 0 {
		return codeBuf.String()
	}
	return body
}

// trimRenderedToolBody removes extra terminal newlines at the end of a
// syntax-highlighted write preview without dropping trailing ANSI SGR resets.
// Chroma can place reset codes *after* a newline, so TrimRight alone misses it.
func trimRenderedToolBody(body string) string {
	var sgrSuffix string
	for {
		body = strings.TrimRight(body, "\r\n")
		start := strings.LastIndex(body, "\x1b[")
		if start < 0 || !strings.HasSuffix(body, "m") {
			break
		}
		sequence := body[start:]
		if len(sequence) < 3 {
			break
		}
		valid := true
		for i := 2; i < len(sequence)-1; i++ {
			if c := sequence[i]; (c < '0' || c > '9') && c != ';' {
				valid = false
				break
			}
		}
		if !valid {
			break
		}
		sgrSuffix = sequence + sgrSuffix
		body = body[:start]
	}
	return body + sgrSuffix
}

func RenderCollapsedNotice(w io.Writer, lineCount int, theme style.UITheme) {
	renderCollapsedToolNotice(w, lineCount, "", theme)
}

func renderCollapsedToolNotice(w io.Writer, lineCount int, toolName string, theme style.UITheme) {
	markerColor := theme.TextMuted
	if toolName != "" {
		if family := ToolFamilyColor(toolName, theme); family != nil {
			markerColor = family
		}
	}
	collapseMarker := style.NewStyle().Foreground(markerColor).Render("⋮  ")
	unit := "lines"
	if lineCount == 1 {
		unit = "line"
	}
	msg := fmt.Sprintf("%d %s hidden", lineCount, unit)
	fmt.Fprintln(w, collapseMarker+style.NewStyle().Foreground(theme.TextMuted).Italic(true).Render(msg))
}

func toolOutputIsCollapsible(toolName, argsJSON, output string, isError bool) bool {
	toolName = domaintool.NormalizeName(toolName)
	if isError {
		return strings.TrimSpace(output) != ""
	}
	switch toolName {
	case "ask_user":
		_, opts, _ := parseAskUserRenderArgs(argsJSON)
		return len(opts) > 0
	case "todo":
		return strings.Contains(strings.TrimRight(output, "\r\n"), "\n")
	case "write":
		content, ok := filetool.ExtractFileContent(argsJSON)
		return ok && content != ""
	case "get_task_status", "stop_task":
		return strings.Contains(output, "Output:\n")
	}
	if toolName == "bash" || IsCommandLikeTool(toolName) {
		target := strings.ReplaceAll(strings.ReplaceAll(ExtractToolTarget(toolName, argsJSON), "\r\n", "\n"), "\r", "\n")
		if strings.Contains(strings.TrimSpace(target), "\n") {
			return true
		}
	}
	return strings.TrimRight(output, "\r\n") != ""
}

func RenderToolOutput(w io.Writer, output string, isError bool, collapse bool, theme style.UITheme, toolName string, argsJSON string, bodyWasStreamed bool) {
	RenderToolOutputWithOptions(w, output, isError, collapse, theme, toolName, argsJSON, bodyWasStreamed, true)
}

func RenderToolOutputWithOptions(w io.Writer, output string, isError bool, collapse bool, theme style.UITheme, toolName string, argsJSON string, bodyWasStreamed bool, bashSyntaxColor bool) {
	RenderToolOutputWithStats(w, output, isError, collapse, theme, toolName, argsJSON, bodyWasStreamed, bashSyntaxColor, nil)
}

func RenderToolOutputWithStats(w io.Writer, output string, isError bool, collapse bool, theme style.UITheme, toolName string, argsJSON string, bodyWasStreamed bool, bashSyntaxColor bool, lineChanges *evidence.LineChanges) {
	toolName = domaintool.NormalizeName(toolName)
	if !isError {
		if toolName == "todo" {
			// Single-line todo counts (such as "Plan updated: ...") and streamed
			// todo checklists should always render as a styled summary row instead
			// of collapsing a single status line behind "1 line hidden".
			trimmed := strings.TrimRight(output, "\r\n")
			if bodyWasStreamed || !strings.Contains(trimmed, "\n") {
				summary, _, _ := strings.Cut(trimmed, "\n")
				if summary = strings.TrimSpace(summary); summary != "" {
					fmt.Fprintln(w, style.NewStyle().Foreground(theme.Success).Render("└  "+summary))
					return
				}
			}
		}
		// Never suppress the write completion line just because its code was
		// streamed. Emit only the saved-file summary, not the raw tool output.
		if toolName == "write" {
			if !bodyWasStreamed && !collapse {
				if content, ok := filetool.ExtractFileContent(argsJSON); ok && content != "" {
					// Match live streaming: the summary follows the last content
					// line directly, even if Chroma puts ANSI resets after
					// trailing newlines. A blank line belongs between calls,
					// not between a write body and its verified result.
					body := highlightToolBody(content, toolName, argsJSON, false, false, theme)
					fmt.Fprintln(w, trimRenderedToolBody(body))
				}
			}
			renderWriteSummary(w, theme, toolName, argsJSON, output, !collapse)
			return
		}
		if (IsWriteLikeTool(toolName) || IsCommandLikeTool(toolName)) && bodyWasStreamed {
			return
		}
		if IsWriteLikeTool(toolName) {
			renderWriteSummary(w, theme, toolName, argsJSON, output, !collapse)
			return
		}
		if toolName == "get_task_status" || toolName == "stop_task" {
			renderTaskSummary(w, theme, toolName, argsJSON, output, collapse)
			return
		}
		if toolName == "subagent" {
			trimmed := strings.TrimRight(output, "\r\n")
			first, rest, hasRest := strings.Cut(trimmed, "\n")
			firstTrim := strings.TrimSpace(first)
			hasSummary := strings.HasPrefix(firstTrim, "[") && strings.HasSuffix(firstTrim, "]")
			body := trimmed
			if hasSummary {
				body = rest
			}
			hasBody := strings.TrimSpace(body) != ""
			if hasSummary {
				summary := strings.Trim(firstTrim, "[]")
				if summary != "" {
					if collapse || !hasBody {
						fmt.Fprintln(w, style.NewStyle().Foreground(theme.Success).Render("└  "+summary))
					} else {
						fmt.Fprintln(w, style.NewStyle().Foreground(theme.Success).Render(summary))
					}
				}
			}
			if hasBody {
				if collapse {
					renderCollapsedToolNotice(w, strings.Count(strings.TrimRight(body, "\r\n"), "\n")+1, toolName, theme)
				} else {
					var mdBuf bytes.Buffer
					markdown.RenderMarkdownContent(&mdBuf, style.SanitizeTerminalText(body), theme)
					rendered := strings.TrimRight(mdBuf.String(), "\r\n")
					if rendered != "" {
						fmt.Fprintln(w, rendered)
					}
				}
			} else if !hasSummary && !hasRest {
				return
			}
			return
		}
	}

	if isError && toolName == "bash" && bodyWasStreamed {
		finalDot := RenderToolSymbol(toolName, ToolStatusError, theme)
		message := "Command failed"
		if first, ok := strings.CutPrefix(output, "[Command Failed: "); ok {
			if detail, _, found := strings.Cut(first, "]"); found {
				message += ": " + detail
			}
		}
		fmt.Fprintln(w, style.NewStyle().Foreground(theme.Error).Bold(true).Render(fmt.Sprintf("└  %s %s", finalDot, message)))
		fmt.Fprintln(w, "   "+failureAdvice(output, toolName))
		return
	}

	if isError {
		renderFailure(w, output, toolName, collapse, theme)
		return
	}
	isBashTool := toolName == "bash" || IsCommandLikeTool(toolName)
	body := output
	exitFooter := ""
	if isBashTool {
		body, exitFooter = syntax.SplitBashExitCodeFooter(body)
	}
	isJSON := false
	if !isError {
		if toolName == "ask_user" {
			renderAskUserOutput(w, body, argsJSON, collapse, bodyWasStreamed, theme)
			return
		}
		if (!collapse || (!isBashTool && !isCodeContentTool(toolName))) && (!isBashTool || bashSyntaxColor) {
			trimmedBody := strings.TrimSpace(body)
			if (strings.HasPrefix(trimmedBody, "{") && strings.HasSuffix(trimmedBody, "}")) || (strings.HasPrefix(trimmedBody, "[") && strings.HasSuffix(trimmedBody, "]")) {
				var temp any
				if json.Unmarshal([]byte(trimmedBody), &temp) == nil {
					if collapse && !isBashTool && !isCodeContentTool(toolName) {
						renderStructuredSummary(w, temp, theme)
						return
					}
					if pretty, err := json.MarshalIndent(temp, "", "  "); err == nil {
						body = string(pretty)
						isJSON = true
					}
				}
			}
		}
		if collapse {
			body = strings.TrimRight(body, "\r\n")
			lineCount := 0
			if body != "" {
				lineCount = strings.Count(body, "\n") + 1
			}
			if exitFooter == "[Command exit code: 0]" && lineCount > 0 {
				exitFooter = ""
			}
			totalLines := lineCount
			if exitFooter != "" {
				if totalLines > 0 {
					totalLines += 2
				} else {
					totalLines = 1
				}
			}
			if totalLines > 0 {
				renderCollapsedToolNotice(w, totalLines, toolName, theme)
			}
			if IsEditLikeTool(toolName) {
				renderEditSummary(w, theme, toolName, argsJSON, output, lineChanges)
			}
			return
		}
		if toolName == "grep" && !strings.Contains(body, "\x1b[") {
			body = syntax.HighlightGrepBody(body, theme)
		} else if isBashTool {
			if bashSyntaxColor && !style.IsSyntaxDisabled(theme.ChromaStyle) && !strings.Contains(body, "\x1b[") {
				cmdTarget := ExtractToolTarget(toolName, argsJSON)
				if isJSON {
					body = highlightToolBody(body, toolName, argsJSON, true, bodyWasStreamed, theme)
				} else if syntax.LooksLikeBashGrepOutput(body) {
					body = syntax.HighlightBashGrepBody(body, theme)
				} else if syntax.ShellOutputLanguage(cmdTarget, body) != "plaintext" {
					body = highlightToolBody(body, toolName, argsJSON, false, bodyWasStreamed, theme)
				}
			}
		} else if (isCodeContentTool(toolName) || isJSON) && !strings.Contains(body, "\x1b[") {
			body = highlightToolBody(body, toolName, argsJSON, isJSON, bodyWasStreamed, theme)
		}
	}

	body = strings.TrimRight(body, "\r\n")
	hasLines := body != ""
	if exitFooter == "[Command exit code: 0]" && hasLines {
		// Match live streaming: streamed bash output omits the redundant zero
		// exit footer so final redraw and history replay do not shift layout.
		// Keep the footer for silent commands (no stdout) and non-zero exits.
		exitFooter = ""
	}

	if hasLines {
		bodyStyle := style.NewStyle().Foreground(theme.Text)
		isDiffTool := IsEditLikeTool(toolName)
		var out strings.Builder
		out.Grow(len(body) + 64)
		for line := range strings.SplitSeq(body, "\n") {
			if isDiffTool {
				if styled, ok := styleDiffOutputLine(line, theme); ok {
					out.WriteString(styled)
					out.WriteByte('\n')
					continue
				}
			}
			if strings.Contains(line, "\x1b[") {
				out.WriteString(line)
			} else {
				out.WriteString(bodyStyle.Render(line))
			}
			out.WriteByte('\n')
		}
		_, _ = io.WriteString(w, out.String())
	}
	if exitFooter != "" {
		if hasLines {
			fmt.Fprintln(w)
		}
		fmt.Fprintln(w, style.NewStyle().Foreground(theme.TextMuted).Render(exitFooter))
	}
	if IsEditLikeTool(toolName) {
		renderEditSummary(w, theme, toolName, argsJSON, output, lineChanges)
	}
}

// parseAskUserRenderArgs extracts the complete question, option list, and
// recommended label from an ask_user tool call's JSON arguments.
func parseAskUserRenderArgs(argsJSON string) (question string, options []domaintool.AskUserOption, recommended string) {
	trimmed := strings.TrimSpace(argsJSON)
	if trimmed == "" {
		return "", nil, ""
	}
	var raw struct {
		Question    string          `json:"question"`
		Prompt      string          `json:"prompt"`
		Message     string          `json:"message"`
		Options     json.RawMessage `json:"options"`
		Recommended string          `json:"recommended"`
	}
	if err := json.Unmarshal([]byte(trimmed), &raw); err != nil {
		if err2 := json.Unmarshal([]byte(RepairArgsJSON(trimmed)), &raw); err2 != nil {
			return ExtractToolTarget("ask_user", trimmed), nil, ""
		}
	}
	question = strings.TrimSpace(domaintool.FirstNonEmpty(raw.Question, raw.Prompt, raw.Message))
	recommended, _ = domaintool.StripRecommendedTag(strings.TrimSpace(raw.Recommended))
	if len(raw.Options) == 0 || string(raw.Options) == "null" {
		return question, nil, recommended
	}
	var strOpts []string
	if json.Unmarshal(raw.Options, &strOpts) == nil {
		for _, s := range strOpts {
			lbl, tag := domaintool.StripRecommendedTag(s)
			if lbl != "" {
				options = append(options, domaintool.AskUserOption{Label: lbl, Recommended: tag})
			}
		}
		return question, options, recommended
	}
	var objOpts []domaintool.AskUserOption
	if json.Unmarshal(raw.Options, &objOpts) == nil {
		for _, o := range objOpts {
			lbl, tag := domaintool.StripRecommendedTag(o.Label)
			if lbl != "" {
				options = append(options, domaintool.AskUserOption{Label: lbl, Description: strings.TrimSpace(o.Description), Recommended: o.Recommended || tag})
			}
		}
		return question, options, recommended
	}
	var mixed []json.RawMessage
	if json.Unmarshal(raw.Options, &mixed) == nil {
		for _, item := range mixed {
			var s string
			if json.Unmarshal(item, &s) == nil {
				lbl, tag := domaintool.StripRecommendedTag(s)
				if lbl != "" {
					options = append(options, domaintool.AskUserOption{Label: lbl, Recommended: tag})
				}
				continue
			}
			var o domaintool.AskUserOption
			if json.Unmarshal(item, &o) == nil {
				lbl, tag := domaintool.StripRecommendedTag(o.Label)
				if lbl != "" {
					options = append(options, domaintool.AskUserOption{Label: lbl, Description: strings.TrimSpace(o.Description), Recommended: o.Recommended || tag})
				}
			}
		}
	}
	return question, options, recommended
}

func extractAskUserAnswer(output string) (legacyQuestion, answer string) {
	trimmed := strings.TrimSpace(output)
	if rest, ok := strings.CutPrefix(trimmed, "User response to question "); ok {
		if qQuoted, err := strconv.QuotedPrefix(rest); err == nil {
			if aQuoted, ok := strings.CutPrefix(rest[len(qQuoted):], ": Selected "); ok {
				if unqA, err := strconv.Unquote(aQuoted); err == nil {
					unqQ, _ := strconv.Unquote(qQuoted)
					return unqQ, strings.TrimSpace(unqA)
				}
			}
		}
	}
	return "", trimmed
}

// renderAskUserOutput renders the completed ask_user Q&A cleanly:
//   - On history/replay/non-interactive (!bodyWasStreamed), shows the COMPLETE
//     soft-wrapped question inside an accented block, plus offered options when
//     expanded (or a subtle expand hint when collapsed).
//   - Always shows the user's selected answer (never hidden by collapse).
func renderAskUserOutput(w io.Writer, output, argsJSON string, collapse, bodyWasStreamed bool, theme style.UITheme) {
	question, options, recommended := parseAskUserRenderArgs(argsJSON)
	legacyQ, answer := extractAskUserAnswer(output)
	if question == "" {
		question = legacyQ
	}
	width := markdown.RenderWidth(w)
	if width <= 0 {
		width = 80
	}
	bodyMax := min(max(24, width-6), 88)

	bar := style.NewStyle().Foreground(theme.Primary).Render("│")
	qStyle := style.NewStyle().Foreground(theme.Text)
	mutedStyle := style.NewStyle().Foreground(theme.TextMuted)
	chosenStyle := style.NewStyle().Foreground(theme.Success).Bold(true)
	recStyle := style.NewStyle().Foreground(theme.Highlight)

	if !bodyWasStreamed && question != "" {
		for _, ql := range style.WrapPlainText(question, bodyMax) {
			fmt.Fprintf(w, "  %s %s\n", bar, qStyle.Render(ql))
		}
		if len(options) > 0 {
			if collapse {
				unit := "options"
				if len(options) == 1 {
					unit = "option"
				}
				hint := fmt.Sprintf("⋮ %d %s hidden", len(options), unit)
				fmt.Fprintf(w, "  %s   %s\n", bar, mutedStyle.Italic(true).Render(hint))
			} else {
				for _, opt := range options {
					isSelected := answer != "" && strings.EqualFold(opt.Label, answer)
					isRec := opt.Recommended || (recommended != "" && strings.EqualFold(opt.Label, recommended))
					recBadge := ""
					if isRec {
						recBadge = " " + recStyle.Render("★")
					}
					if isSelected {
						fmt.Fprintf(w, "  %s   %s %s%s\n", bar, chosenStyle.Render("✓"), chosenStyle.Render(SanitizeTerminalText(opt.Label)), recBadge)
					} else {
						fmt.Fprintf(w, "  %s   %s %s%s\n", bar, mutedStyle.Render("○"), mutedStyle.Render(SanitizeTerminalText(opt.Label)), recBadge)
					}
					if opt.Description != "" {
						for _, dl := range style.WrapPlainText(opt.Description, max(16, bodyMax-6)) {
							fmt.Fprintf(w, "  %s       %s\n", bar, mutedStyle.Render(dl))
						}
					}
				}
			}
		}
	}

	if answer == "" {
		return
	}
	switch {
	case strings.EqualFold(answer, "operation cancelled by user"):
		fmt.Fprintf(w, "  %s\n", mutedStyle.Italic(true).Render("└  × Cancelled"))
	case strings.EqualFold(answer, "other: wrote nothing"):
		fmt.Fprintf(w, "  %s\n", mutedStyle.Italic(true).Render("└  × Empty answer"))
	default:
		ansLines := style.WrapPlainText(answer, max(20, bodyMax-4))
		if len(ansLines) == 0 {
			ansLines = []string{SanitizeTerminalText(answer)}
		}
		ansStyle := style.NewStyle().Foreground(theme.Text).Bold(true)
		fmt.Fprintf(w, "  %s%s\n", chosenStyle.Render("└  ✓ "), ansStyle.Render(ansLines[0]))
		for _, extra := range ansLines[1:] {
			fmt.Fprintf(w, "       %s\n", ansStyle.Render(extra))
		}
	}
}

func resolveAbsTargetPath(target string) string {
	if target == "" || filepath.IsAbs(target) {
		return target
	}
	if cwd, err := os.Getwd(); err == nil {
		return filepath.Join(cwd, target)
	}
	return target
}

func displayTargetPath(target string) string {
	target = strings.TrimSpace(target)
	if target == "" || !filepath.IsAbs(target) {
		return target
	}
	if cwd, err := os.Getwd(); err == nil {
		if rel, err := filepath.Rel(cwd, target); err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return rel
		}
	}
	return target
}
