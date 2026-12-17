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

	filetool "loop/pkg/agent/tool/file"
	"loop/pkg/domain/evidence"
	domaintool "loop/pkg/domain/tool"
	"loop/pkg/ui/render/markdown"
	"loop/pkg/ui/render/syntax"
	"loop/pkg/ui/style"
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
	collapseMarker := style.NewStyle().Foreground(theme.TextMuted).Render("⋮  ")
	unit := "lines"
	if lineCount == 1 {
		unit = "line"
	}
	msg := fmt.Sprintf("%s%d %s hidden · Ctrl+O to expand (or click)", collapseMarker, lineCount, unit)
	fmt.Fprintln(w, style.NewStyle().Foreground(theme.TextMuted).Italic(true).Render(msg))
}

func toolOutputIsCollapsible(toolName, argsJSON, output string, isError bool) bool {
	toolName = domaintool.NormalizeName(toolName)
	if isError {
		return strings.TrimSpace(output) != ""
	}
	switch toolName {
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
					fmt.Fprintln(w, style.NewStyle().Foreground(theme.Success).Render("⎿  "+summary))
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
		}
		if toolName == "get_task_status" || toolName == "stop_task" {
			renderTaskSummary(w, theme, toolName, argsJSON, output, collapse)
			return
		}
		if toolName == "subagent" && collapse {
			trimmed := strings.TrimRight(output, "\r\n")
			first, rest, hasRest := strings.Cut(trimmed, "\n")
			summary := strings.Trim(strings.TrimSpace(first), "[]")
			if summary != "" {
				fmt.Fprintln(w, style.NewStyle().Foreground(theme.Success).Render("⎿  "+summary))
			}
			if hasRest && strings.TrimSpace(rest) != "" {
				RenderCollapsedNotice(w, strings.Count(strings.TrimRight(rest, "\r\n"), "\n")+1, theme)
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
		fmt.Fprintln(w, style.NewStyle().Foreground(theme.Error).Bold(true).Render(fmt.Sprintf("⎿  %s %s", finalDot, message)))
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
			body = askUserSelectionSummary(body)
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
				RenderCollapsedNotice(w, totalLines, theme)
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

// FormatEditDiffLines styles unified diff lines using the active theme colors.
func FormatEditDiffLines(diff string, theme style.UITheme) []string {
	body := strings.TrimRight(diff, "\r\n")
	if body == "" {
		return nil
	}
	rawLines := strings.Split(body, "\n")
	bodyStyle := style.NewStyle().Foreground(theme.Text)
	out := make([]string, 0, len(rawLines))
	for _, line := range rawLines {
		if styled, ok := styleDiffOutputLine(line, theme); ok {
			out = append(out, styled)
		} else if strings.Contains(line, "\x1b[") {
			out = append(out, line)
		} else {
			out = append(out, bodyStyle.Render(line))
		}
	}
	return out
}

func styleDiffOutputLine(line string, theme style.UITheme) (string, bool) {
	if strings.HasPrefix(line, "\x1b[32m") {
		return style.NewStyle().Foreground(theme.Success).Render(style.StripAnsi(line)), true
	}
	if strings.HasPrefix(line, "\x1b[31m") {
		return style.NewStyle().Foreground(theme.Error).Render(style.StripAnsi(line)), true
	}
	return line, false
}

// The complete question and answer remain in model history. The question is
// already visible in the menu or tool heading, so display only the answer here.
func askUserSelectionSummary(output string) string {
	rest, ok := strings.CutPrefix(output, "User response to question ")
	if !ok {
		return output
	}
	question, err := strconv.QuotedPrefix(rest)
	if err != nil {
		return output
	}
	answer, ok := strings.CutPrefix(rest[len(question):], ": Selected ")
	if !ok {
		return output
	}
	if _, err := strconv.Unquote(answer); err != nil {
		return output
	}
	return "⎿  Selected " + answer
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

func renderWriteSummary(w io.Writer, theme style.UITheme, toolName string, argsJSON string, output string, showPath bool) {
	toolName = domaintool.NormalizeName(toolName)
	target := ExtractToolTarget(toolName, argsJSON)
	sizeBytes := int64(-1)
	firstLine, _, _ := strings.Cut(output, "\n")
	if message, ok := strings.CutPrefix(firstLine, "Successfully wrote "); ok {
		if count, savedPath, ok := strings.Cut(message, " bytes to "); ok {
			if n, err := strconv.ParseInt(count, 10, 64); err == nil && n >= 0 {
				sizeBytes = n
				if strings.TrimSpace(savedPath) != "" {
					target = strings.TrimSpace(savedPath)
				}
			}
		}
	}
	if target == "" {
		return
	}

	displayPath := displayTargetPath(target)
	if sizeBytes < 0 {
		absPath := resolveAbsTargetPath(target)
		if fi, err := os.Stat(absPath); err == nil && fi.Mode().IsRegular() {
			sizeBytes = fi.Size()
		} else if contents, ok := filetool.ExtractFileContent(argsJSON); ok {
			sizeBytes = int64(len(contents))
		}
	}

	branchStyle := style.NewStyle().Foreground(theme.Border).Render("⎿  ")
	pathStyle := style.NewStyle().Foreground(theme.Text)
	if sizeBytes >= 0 {
		sizeStyle := style.NewStyle().Foreground(theme.TextMuted)
		// Omit the repeated path when no file body sits between the header and
		// summary (empty 0-byte writes or collapsed mode).
		if !showPath || sizeBytes == 0 {
			fmt.Fprintf(w, "%s%s\n", branchStyle, sizeStyle.Render(fmt.Sprintf("(%d bytes)", sizeBytes)))
			return
		}
		fmt.Fprintf(w, "%s%s %s\n", branchStyle,
			pathStyle.Render(displayPath), sizeStyle.Render(fmt.Sprintf("(%d bytes)", sizeBytes)))
		return
	}
	fmt.Fprintf(w, "%s%s\n", branchStyle, pathStyle.Render(displayPath))
}

// CountDiffLines counts the number of added and deleted lines from diff output.
func CountDiffLines(diffText string) (added int, deleted int) {
	for rawLine := range strings.SplitSeq(diffText, "\n") {
		trimmed := strings.TrimSpace(style.StripAnsi(rawLine))
		if trimmed == "" || trimmed == "..." {
			continue
		}
		if strings.Contains(rawLine, "\x1b[32m") {
			added++
			continue
		}
		if strings.Contains(rawLine, "\x1b[31m") {
			deleted++
			continue
		}
		if fields := strings.Fields(trimmed); len(fields) >= 2 {
			switch fields[1] {
			case "+":
				added++
				continue
			case "-":
				deleted++
				continue
			}
		}
		if strings.HasPrefix(trimmed, "+") && !strings.HasPrefix(trimmed, "+++") {
			added++
		} else if strings.HasPrefix(trimmed, "-") && !strings.HasPrefix(trimmed, "---") {
			deleted++
		}
	}
	return added, deleted
}

// CountDiffChanges computes modified, added, and deleted line counts from diff output.
func CountDiffChanges(diffText string) evidence.LineChanges {
	var stats evidence.LineChanges
	var delCount, insCount int
	flush := func() {
		if delCount == 0 && insCount == 0 {
			return
		}
		modified := min(delCount, insCount)
		stats.Modified += modified
		stats.Added += insCount - modified
		stats.Deleted += delCount - modified
		delCount, insCount = 0, 0
	}
	for rawLine := range strings.SplitSeq(diffText, "\n") {
		trimmed := strings.TrimSpace(style.StripAnsi(rawLine))
		if trimmed == `\ No newline at end of file` {
			continue
		}
		if trimmed == "" || trimmed == "..." {
			flush()
			continue
		}
		if strings.Contains(rawLine, "\x1b[32m") {
			insCount++
			continue
		}
		if strings.Contains(rawLine, "\x1b[31m") {
			delCount++
			continue
		}
		if fields := strings.Fields(trimmed); len(fields) >= 2 {
			switch fields[1] {
			case "+":
				insCount++
				continue
			case "-":
				delCount++
				continue
			}
		}
		if strings.HasPrefix(trimmed, "+") && !strings.HasPrefix(trimmed, "+++") {
			insCount++
		} else if strings.HasPrefix(trimmed, "-") && !strings.HasPrefix(trimmed, "---") {
			delCount++
		} else {
			flush()
		}
	}
	flush()
	return stats
}

// FormatDiffStats colors added and deleted line counts independently.
func FormatDiffStats(added, deleted int, theme style.UITheme) string {
	addedStyle := style.NewStyle().Foreground(theme.Success)
	deletedStyle := style.NewStyle().Foreground(theme.Error)
	return fmt.Sprintf("%s / %s lines",
		addedStyle.Render(fmt.Sprintf("+%d", added)),
		deletedStyle.Render(fmt.Sprintf("-%d", deleted)),
	)
}

// FormatDiffLineChanges colors modified (warning/orange), added (success/green),
// and deleted (error/red) line counts independently.
func FormatDiffLineChanges(stats evidence.LineChanges, theme style.UITheme) string {
	modifiedStyle := style.NewStyle().Foreground(theme.Warning)
	addedStyle := style.NewStyle().Foreground(theme.Success)
	deletedStyle := style.NewStyle().Foreground(theme.Error)
	return fmt.Sprintf("%s %s %s",
		modifiedStyle.Render(fmt.Sprintf("~%d", stats.Modified)),
		addedStyle.Render(fmt.Sprintf("+%d", stats.Added)),
		deletedStyle.Render(fmt.Sprintf("-%d", stats.Deleted)),
	)
}

func renderEditSummary(w io.Writer, theme style.UITheme, toolName string, argsJSON string, output string, lineChanges *evidence.LineChanges) {
	toolName = domaintool.NormalizeName(toolName)
	if ExtractToolTarget(toolName, argsJSON) == "" && lineChanges == nil {
		return
	}

	var stats evidence.LineChanges
	if lineChanges != nil {
		stats = *lineChanges
	} else {
		stats = CountDiffChanges(output)
	}

	branchStyle := style.NewStyle().Foreground(theme.Border).Render("⎿  ")
	mutedStyle := style.NewStyle().Foreground(theme.TextMuted)
	statsDesc := FormatDiffLineChanges(stats, theme)
	fmt.Fprintf(w, "%s%s%s%s\n", branchStyle, mutedStyle.Render("("), statsDesc, mutedStyle.Render(")"))
}

func renderTaskSummary(w io.Writer, theme style.UITheme, toolName, argsJSON, output string, collapse bool) {
	if strings.TrimSpace(output) == "No background tasks registered." {
		fmt.Fprintln(w, style.NewStyle().Foreground(theme.TextMuted).Render("⎿  No background tasks registered."))
		return
	}
	sections := strings.Split(output, "\n\n---\n\n")
	for _, section := range sections {
		renderSingleTaskSummary(w, theme, toolName, argsJSON, section, len(sections) == 1, collapse)
	}
}

func renderSingleTaskSummary(w io.Writer, theme style.UITheme, toolName, argsJSON, output string, single bool, collapse bool) {
	id := ""
	if single {
		id = ExtractToolTarget(toolName, argsJSON)
		if id == "all" || strings.Contains(id, ",") {
			id = ""
		}
	}
	if id == "" {
		fields := strings.Fields(output)
		if len(fields) > 1 && fields[0] == "Task" {
			id = fields[1]
		}
	}
	if id == "" {
		id = "task"
	}
	status := "running"
	lower := strings.ToLower(output)
	if toolName == "stop_task" {
		status = "killed"
	} else {
		for _, candidate := range []string{"completed", "killed", "failed"} {
			if strings.Contains(lower, "currently: "+candidate) || strings.Contains(lower, "status: "+candidate) {
				status = candidate
				break
			}
		}
	}
	command := ""
	first, _, _ := strings.Cut(output, "\n")
	if start := strings.Index(first, "("); start >= 0 {
		if end := strings.LastIndex(first, ")"); end > start {
			command = first[start+1 : end]
		}
	}
	body := ""
	if _, tail, ok := strings.Cut(output, "Output:\n"); ok {
		body = tail
	}
	RenderBackgroundTask(w, id, command, status, body, collapse, theme)
}
