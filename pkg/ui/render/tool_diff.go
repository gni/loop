package render

import (
	"fmt"
	"io"
	"strconv"
	"strings"

	filetool "github.com/gni/loop/pkg/agent/tool/file"
	"github.com/gni/loop/pkg/domain/evidence"
	domaintool "github.com/gni/loop/pkg/domain/tool"
	"github.com/gni/loop/pkg/ui/style"
)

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
	switch classifyDiffLine(line, strings.TrimSpace(style.StripAnsi(line))) {
	case 1:
		return style.NewStyle().Foreground(theme.Success).Render(style.StripAnsi(line)), true
	case -1:
		return style.NewStyle().Foreground(theme.Error).Render(style.StripAnsi(line)), true
	default:
		return line, false
	}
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
		if contents, ok := filetool.ExtractFileContent(argsJSON); ok {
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

func isPlainNumberedDiffSign(raw string) int {
	i := 0
	for i < len(raw) && raw[i] >= '0' && raw[i] <= '9' {
		i++
	}
	if i == 0 {
		return 0
	}
	spaces := 0
	for i+spaces < len(raw) && raw[i+spaces] == ' ' {
		spaces++
	}
	if spaces == 0 || i+spaces+1 >= len(raw) {
		return 0
	}
	// diff.go pads line numbers to width=max(4, len(digits)), using 1 space
	// before '+'/'-' for changed rows and 3 spaces for context rows.
	if spaces >= max(4, i)-i+3 {
		return 0
	}
	if raw[i+spaces+1] != ' ' {
		return 0
	}
	switch raw[i+spaces] {
	case '+':
		return 1
	case '-':
		return -1
	default:
		return 0
	}
}

func classifyDiffLine(rawLine, trimmed string) int {
	if strings.Contains(rawLine, "\x1b[32m") {
		return 1
	}
	if strings.Contains(rawLine, "\x1b[31m") {
		return -1
	}
	if sign := isPlainNumberedDiffSign(rawLine); sign != 0 {
		return sign
	}
	if strings.HasPrefix(trimmed, "+") && !strings.HasPrefix(trimmed, "+++") {
		return 1
	}
	if strings.HasPrefix(trimmed, "-") && !strings.HasPrefix(trimmed, "---") {
		return -1
	}
	return 0
}

// CountDiffLines counts the number of added and deleted lines from diff output.
func CountDiffLines(diffText string) (added int, deleted int) {
	for rawLine := range strings.SplitSeq(diffText, "\n") {
		trimmed := strings.TrimSpace(style.StripAnsi(rawLine))
		if trimmed == "" || trimmed == "..." {
			continue
		}
		switch classifyDiffLine(rawLine, trimmed) {
		case 1:
			added++
		case -1:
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
		stats.AddHunk(delCount, insCount)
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
		switch classifyDiffLine(rawLine, trimmed) {
		case 1:
			insCount++
		case -1:
			delCount++
		default:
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
