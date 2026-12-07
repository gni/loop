package render

import (
	"encoding/json"
	"fmt"
	"image/color"
	"io"
	"strings"
	"unicode"

	"loop/pkg/domain/task"
	"loop/pkg/ui/render/markdown"
	"loop/pkg/ui/render/scrollback"
	"loop/pkg/ui/style"
)

// taskStateIsCollapsible reports whether a task_state progress report has
// details hidden in collapsed mode (plan steps or truncated remaining items).
func taskStateIsCollapsible(output, arguments string) bool {
	var report struct {
		task.State
		Pending int `json:"pending"`
	}
	if task.DecodeProgressReport(output, &report) != nil || report.Status == "" {
		return strings.TrimRight(output, "\r\n") != ""
	}
	state := report.State
	if len(state.Remaining) == 0 {
		var args struct {
			Remaining []string `json:"remaining"`
		}
		if json.Unmarshal([]byte(arguments), &args) == nil && len(args.Remaining) > 0 {
			state.Remaining = args.Remaining
		}
	}
	return len(state.Plan) > 0 || len(state.Remaining) > 3
}

// Presentation only: the tool's JSON stays unchanged in model and saved history.
func renderTaskState(w io.Writer, output, arguments string, collapse bool, theme style.UITheme) bool {
	var report struct {
		task.State
		Verification   json.RawMessage `json:"verification"`
		StepsCompleted int             `json:"steps_completed"`
		StepsTotal     int             `json:"steps_total"`
		Pending        int             `json:"pending"`
	}
	if task.DecodeProgressReport(output, &report) != nil || report.Status == "" {
		return false
	}
	state := report.State
	if state.Summary == "" || len(state.Remaining) == 0 {
		var args struct {
			Summary   string   `json:"summary"`
			Remaining []string `json:"remaining"`
		}
		if json.Unmarshal([]byte(arguments), &args) == nil {
			if state.Summary == "" {
				state.Summary = args.Summary
			}
			if len(state.Remaining) == 0 && len(args.Remaining) > 0 {
				state.Remaining = args.Remaining
			}
		}
	}
	if state.Status == task.Completed && (report.Pending > 0 || len(state.Pending()) > 0) {
		state.Status = task.Unfinished
		state.Summary = "Work remains in this task report."
	}
	label, symbol, tint := taskStateAppearance(state.Status, theme)
	fmt.Fprintln(w, style.NewStyle().Foreground(tint).Bold(true).Render("⎿  Request: "+symbol+" "+label))
	width := markdown.RenderWidth(w)
	text := func(content, prefix string, tint color.Color) {
		content = strings.Map(func(r rune) rune {
			if unicode.IsControl(r) && r != '\n' {
				return -1
			}
			return r
		}, style.StripAnsi(content))
		prefixCells := style.CellWidth(prefix)
		for i, row := range scrollback.ChatHistoryRows(strings.TrimSpace(content), max(1, width-4-prefixCells)) {
			lead := "   "
			if i == 0 {
				lead += prefix
			} else {
				lead += strings.Repeat(" ", prefixCells)
			}
			fmt.Fprintln(w, lead+style.NewStyle().Foreground(tint).Render(row))
		}
	}
	summary := state.Summary
	if strings.TrimSpace(summary) == "" {
		summary = state.ExpectedOutcome
	}
	if strings.TrimSpace(summary) == "" {
		summary = state.Objective
	}
	if strings.TrimSpace(summary) != "" {
		text(summary, "", theme.Text)
	}
	if report.StepsTotal > 0 {
		text(fmt.Sprintf("%d/%d steps completed", report.StepsCompleted, report.StepsTotal), "", theme.TextMuted)
	}
	if len(state.Plan) > 0 {
		completed := 0
		for _, item := range state.Plan {
			if item.Status == task.Completed {
				completed++
			}
		}
		if report.StepsTotal == 0 {
			text(fmt.Sprintf("%d/%d steps completed", completed, len(state.Plan)), "", theme.TextMuted)
		}
		if !collapse {
			for _, item := range state.Plan {
				_, mark, tint := taskStateAppearance(item.Status, theme)
				text(item.Description, mark+" ", tint)
			}
		}
	}
	if len(state.Remaining) > 0 {
		text("Remaining", "", theme.Warning)
		limit := len(state.Remaining)
		if collapse {
			limit = min(3, limit)
		}
		for _, item := range state.Remaining[:limit] {
			text(item, "• ", theme.Text)
		}
		if limit < len(state.Remaining) {
			text(fmt.Sprintf("%d more · Ctrl+O to expand (or click)", len(state.Remaining)-limit), "", theme.TextMuted)
		}
	}
	return true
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
