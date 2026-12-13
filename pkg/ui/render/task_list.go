package render

import (
	"fmt"
	"image/color"
	"io"
	"strings"
	"time"

	"loop/pkg/agent"
	"loop/pkg/domain/task"
	"loop/pkg/ui/render/markdown"
	"loop/pkg/ui/render/scrollback"
	"loop/pkg/ui/style"
)

func RenderBackgroundTasks(w io.Writer, tasks []agent.TaskInfo, theme style.UITheme) {
	if len(tasks) == 0 {
		fmt.Fprintln(w, "No background tasks. Start a command in the background to track it here.")
		return
	}
	fmt.Fprintln(w, style.NewStyle().Foreground(theme.Primary).Bold(true).Render("Background tasks"))
	width := markdown.RenderWidth(w)
	for _, item := range tasks {
		label, mark, tint := taskStateAppearance(item.Status, theme)
		if item.Status == "killed" {
			label, mark, tint = "Stopped", "-", theme.TextMuted
		}
		line := fmt.Sprintf("%s %s · %s · %s · %s", mark, label, item.ID, item.Duration.Round(time.Second), humanBytes(item.BytesOut))
		fmt.Fprintln(w, style.NewStyle().Foreground(tint).Render(style.TruncateCells(line, max(1, width-2))))
		command := strings.Join(strings.Fields(SanitizeTerminalText(item.Command)), " ")
		fmt.Fprintln(w, "  "+style.NewStyle().Foreground(theme.TextMuted).Render(style.TruncateCells(command, max(1, width-3))))
	}
	fmt.Fprintln(w, "/task view <id> · /task stream <id> · /stop <id>")
}

func RenderBackgroundTask(w io.Writer, id, command, status, output string, collapse bool, theme style.UITheme) {
	label, mark, tint := taskStateAppearance(status, theme)
	if status == "killed" {
		label, mark, tint = "Stopped", "-", theme.TextMuted
	}
	fmt.Fprintln(w, style.NewStyle().Foreground(tint).Bold(true).Render("⎿  "+mark+" "+label)+" · "+SanitizeTerminalText(id))
	width := markdown.RenderWidth(w)
	if command != "" {
		fmt.Fprintln(w, "   "+style.NewStyle().Foreground(theme.TextMuted).Render(style.TruncateCells(strings.Join(strings.Fields(SanitizeTerminalText(command)), " "), max(1, width-4))))
	}
	output = strings.TrimSpace(SanitizeTerminalText(output))
	if output == "" || output == "(no output)" {
		message := "No output captured."
		if status == "running" {
			message = "No output yet."
		}
		fmt.Fprintln(w, "   "+message)
		return
	}
	lines := scrollback.ChatHistoryRows(output, max(1, width-4))
	limit := len(lines)
	if collapse {
		limit = min(5, limit)
	}
	for _, line := range lines[:limit] {
		fmt.Fprintln(w, "   "+line)
	}
	if limit < len(lines) {
		RenderCollapsedNotice(w, len(lines)-limit, theme)
	}
}

func humanBytes(size int) string {
	if size >= 1<<20 {
		return fmt.Sprintf("%.1f MiB", float64(size)/(1<<20))
	}
	if size >= 1<<10 {
		return fmt.Sprintf("%.1f KiB", float64(size)/(1<<10))
	}
	return fmt.Sprintf("%d B", size)
}

func taskStateAppearance(status string, theme style.UITheme) (string, string, color.Color) {
	switch status {
	case task.Completed:
		return "Completed", "✓", theme.Success
	case task.Running, "in_progress":
		return "In progress", "◌", theme.Secondary
	case task.Blocked:
		return "Blocked", "!", theme.Warning
	case task.Unverified:
		return "Needs verification", "?", theme.Warning
	case task.Failed:
		return "Failed", "✗", theme.Error
	case task.Cancelled:
		return "Cancelled", "-", theme.TextMuted
	case task.LimitReached:
		return "Limit reached", "!", theme.Warning
	case task.Unfinished:
		return "Unfinished", "○", theme.Warning
	default:
		return "Pending", "○", theme.TextMuted
	}
}
