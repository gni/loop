package render

import (
	"fmt"
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"time"

	domaintool "github.com/gni/loop/pkg/domain/tool"
	"github.com/gni/loop/pkg/ui/render/syntax"
	"github.com/gni/loop/pkg/ui/style"
)

func padRightCells(text string, width int) string {
	return style.PadRightCells(text, width)
}

// TailCells returns s unchanged when its display width fits within maxCells;
// otherwise it keeps the trailing grapheme clusters fitting alongside "…".
func TailCells(s string, maxCells int) string {
	if maxCells <= 0 {
		return ""
	}
	if style.CellWidth(s) <= maxCells {
		return s
	}
	if maxCells == 1 {
		return "…"
	}
	type graphemeSpan struct {
		text  string
		width int
	}
	var clusters []graphemeSpan
	for i := 0; i < len(s); {
		cluster, cw, sz := style.NextGrapheme(s[i:])
		clusters = append(clusters, graphemeSpan{text: cluster, width: cw})
		i += sz
	}
	budget := maxCells - 1
	used := 0
	start := len(clusters)
	for start > 0 {
		w := clusters[start-1].width
		if used+w > budget {
			break
		}
		used += w
		start--
	}
	var b strings.Builder
	b.WriteString("…")
	for _, g := range clusters[start:] {
		b.WriteString(g.text)
	}
	return b.String()
}

func isReadLike(lower string) bool {
	return lower == "read" || strings.Contains(lower, "read") || strings.Contains(lower, "view")
}

func isTodoLike(lower string) bool {
	return lower == "todo" || strings.Contains(lower, "todo") || lower == "plan"
}

func isAskLike(lower string) bool {
	return lower == "ask_user" || strings.Contains(lower, "ask")
}

func isSkillLike(lower string) bool {
	return lower == "load_skill" || strings.Contains(lower, "skill")
}

func isTaskStatusLike(lower string) bool {
	return lower == "get_task_status" || lower == "task_list" || lower == "ps"
}

func isTaskKillLike(lower string) bool {
	return lower == "stop_task" || lower == "kill"
}

func IsWriteLikeTool(toolName string) bool {
	toolName = domaintool.NormalizeName(toolName)
	return toolName == "write" || strings.Contains(toolName, "write") || strings.Contains(toolName, "replace")
}

func IsEditLikeTool(toolName string) bool {
	toolName = domaintool.NormalizeName(toolName)
	lower := strings.ToLower(toolName)
	return lower == "edit" || strings.Contains(lower, "edit") || strings.Contains(lower, "patch")
}

func IsCommandLikeTool(toolName string) bool {
	toolName = domaintool.NormalizeName(toolName)
	lower := strings.ToLower(toolName)
	return lower == "bash" || lower == "exec" || lower == "sh" ||
		strings.Contains(lower, "command") || strings.Contains(lower, "shell") || strings.Contains(lower, "run")
}

func GetToolGlyph(toolName string) string {
	toolName = domaintool.NormalizeName(toolName)
	lower := strings.ToLower(toolName)
	switch {
	case isReadLike(lower):
		return "▤"
	case lower == "grep" || strings.Contains(lower, "grep") || strings.Contains(lower, "search"):
		return "⌕"
	case lower == "write" || strings.Contains(lower, "write"):
		return "✚"
	case IsEditLikeTool(lower) || strings.Contains(lower, "replace"):
		return "✐"
	case lower == "bash" || lower == "exec" || lower == "sh" || strings.Contains(lower, "command"):
		return "$"
	case isSkillLike(lower):
		return "✦"
	case isTaskKillLike(lower):
		return "✖"
	case isTaskStatusLike(lower):
		return "⚙"
	case isTodoLike(lower):
		return "≡"
	case isAskLike(lower):
		return "?"
	case lower == "subagent" || lower == "inspect_subagent":
		return "◈"
	default:
		return "●"
	}
}

func ThinkingLineCount(content string) int {
	if content == "" {
		return 0
	}
	lines := strings.Count(content, "\n")
	if !strings.HasSuffix(content, "\n") {
		lines++
	}
	return lines
}

func FormatThinkingSummary(theme style.UITheme, seconds float64, active bool, lines int, showMicroseconds bool) string {
	label := "⋮ thinking…"
	if !active {
		label = "⋮ thought"
		if seconds > 0 {
			label += " (" + style.FormatElapsedDuration(time.Duration(seconds*float64(time.Second)), showMicroseconds) + ")"
		}
	}
	unit := "lines"
	if lines == 1 {
		unit = "line"
	}
	label += fmt.Sprintf(" · %d %s hidden", lines, unit)
	return style.NewStyle().Foreground(theme.TextMuted).Italic(true).Render(label)
}

func RenderToolSymbol(toolName string, status ToolRenderStatus, theme style.UITheme) string {
	toolName = domaintool.NormalizeName(toolName)
	if status == ToolStatusError {
		return style.NewStyle().Foreground(theme.Error).Bold(true).Render("!")
	}

	c := theme.Primary
	if status == ToolStatusSuccess {
		c = theme.Success
	}
	return style.NewStyle().Foreground(c).Render(GetToolGlyph(toolName))
}

func FormatBashCommandLine(symbol string, command string, theme style.UITheme) string {
	return FormatBashCommandLineStyled(symbol, command, theme, true)
}

func FormatBashCommandLineStyled(symbol string, command string, theme style.UITheme, syntaxColor bool) string {
	return FormatBashCommandLineWithOptions(symbol, command, theme, syntaxColor, false)
}

func FormatBashCommandLineWithOptions(symbol string, command string, theme style.UITheme, syntaxColor, collapse bool) string {
	prompt := symbol
	if strings.TrimSpace(prompt) == "" {
		prompt = style.NewStyle().Foreground(theme.Primary).Render("$")
	}
	cmdStyle := style.NewStyle().Foreground(theme.Text)

	command = strings.ReplaceAll(command, "\r\n", "\n")
	command = strings.ReplaceAll(command, "\r", "\n")
	if strings.TrimSpace(command) == "" {
		return prompt
	}

	lines := strings.Split(command, "\n")
	for len(lines) > 0 && strings.TrimSpace(lines[0]) == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) == 0 {
		return prompt
	}
	if len(lines) == 1 {
		lines[0] = strings.TrimSpace(lines[0])
	}
	cleanedLines := make([]string, len(lines))
	for idx, line := range lines {
		cleanedLines[idx] = strings.Map(func(r rune) rune {
			if (r < 32 && r != '\t') || r == 127 {
				return -1
			}
			return r
		}, line)
	}

	hiddenLines := 0
	if collapse && len(cleanedLines) > 1 {
		hiddenLines = len(cleanedLines) - 1
		cleanedLines = cleanedLines[:1]
	}

	var styledLines []string
	if syntaxColor {
		styledLines = syntax.HighlightBashCommandLines(cleanedLines, theme)
	} else {
		styledLines = make([]string, len(cleanedLines))
		for idx, cleaned := range cleanedLines {
			styledLines[idx] = cmdStyle.Render(cleaned)
		}
	}

	if hiddenLines > 0 {
		unit := "lines"
		if hiddenLines == 1 {
			unit = "line"
		}
		suffix := style.NewStyle().Foreground(theme.TextMuted).Italic(true).Render(fmt.Sprintf(" (+%d %s)", hiddenLines, unit))
		return fmt.Sprintf("%s %s%s", prompt, styledLines[0], suffix)
	}

	formatted := make([]string, len(styledLines))
	for idx, styled := range styledLines {
		if idx == 0 {
			formatted[idx] = fmt.Sprintf("%s %s", prompt, styled)
		} else {
			formatted[idx] = fmt.Sprintf("  %s", styled)
		}
	}

	return strings.Join(formatted, "\n")
}

// ToolFamilyColor returns a consistent semantic accent color per tool family
// so collapsed and expanded tool blocks can be distinguished at a glance.
func ToolFamilyColor(toolName string, theme style.UITheme) color.Color {
	toolName = domaintool.NormalizeName(toolName)
	lower := strings.ToLower(toolName)
	switch {
	case isTaskKillLike(lower):
		return theme.Error
	case lower == "subagent" || lower == "inspect_subagent":
		if theme.Secondary != nil && theme.Highlight != nil {
			return style.BlendColor(theme.Secondary, theme.Highlight, 0.5)
		}
		return theme.Secondary
	case isReadLike(lower), lower == "grep", strings.Contains(lower, "search"), lower == "find_files", lower == "ls", lower == "list_directory":
		return theme.Secondary
	case IsCommandLikeTool(lower), isAskLike(lower):
		return theme.Highlight
	case isTodoLike(lower), isSkillLike(lower):
		return theme.Success
	default:
		return theme.Primary
	}
}

func GetActionStyle(toolName string, theme style.UITheme) style.Style {
	return style.NewStyle().Foreground(ToolFamilyColor(toolName, theme)).Bold(true)
}

func FormatToolTitleForWidth(symbol string, toolName string, path string, theme style.UITheme, width int) string {
	toolName = domaintool.NormalizeName(toolName)
	familyColor := ToolFamilyColor(toolName, theme)
	toolStyle := style.NewStyle().Foreground(familyColor).Bold(true)
	pathStyle := style.NewStyle().Foreground(familyColor)
	if theme.Text != nil && familyColor != nil {
		pathStyle = style.NewStyle().Foreground(style.BlendColor(familyColor, theme.Text, 0.35))
	}

	if width <= 0 {
		width = 80
	}
	targetWidth := max(1, width-2)

	path = style.StripAnsi(path)
	path = strings.Join(strings.FieldsFunc(path, func(r rune) bool {
		return r == '\n' || r == '\r' || r == '\t'
	}), " ")
	path = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, path)

	var title string
	if path != "" {
		relPath := path
		isNonFilePathTool := toolName == "get_task_status" ||
			toolName == "stop_task" || toolName == "load_skill" || toolName == "bash" ||
			toolName == "subagent" || toolName == "inspect_subagent"
		if toolName != "ls" && !isNonFilePathTool {
			if wd, err := os.Getwd(); err == nil {
				if rel, err := filepath.Rel(wd, path); err == nil {
					relPath = rel
				}
			}
		}
		symbolLen := style.CellWidth(symbol)
		maxPathCells := max(targetWidth-symbolLen-style.CellWidth(toolName)-6, 8)
		relPath = style.TruncateCells(relPath, maxPathCells)
		if symbol != "" {
			title = fmt.Sprintf("%s %s %s", symbol, toolStyle.Render(toolName), pathStyle.Render(relPath))
		} else {
			title = fmt.Sprintf("%s %s", toolStyle.Render(toolName), pathStyle.Render(relPath))
		}
	} else if symbol != "" {
		title = fmt.Sprintf("%s %s", symbol, toolStyle.Render(toolName))
	} else {
		title = toolStyle.Render(toolName)
	}
	if toolName == "subagent" {
		ruleColor := familyColor
		if ruleColor == nil {
			ruleColor = theme.Border
		}
		borderStyle := style.NewStyle().Foreground(ruleColor)
		lead := borderStyle.Render("── ")
		titleWidth := style.CellWidth(title) + 3 // "── "
		trailLen := max(0, width-titleWidth-1)
		if trailLen > 0 {
			return lead + title + borderStyle.Render(" "+strings.Repeat("─", max(0, trailLen-1)))
		}
		return lead + title
	}
	return title
}

func WrapText(text string, limit int) []string {
	if limit <= 0 {
		return []string{text}
	}
	collapsed := strings.Join(strings.Fields(text), " ")
	if collapsed == "" {
		return []string{""}
	}
	return style.WrapAnsiLine(collapsed, limit)
}
