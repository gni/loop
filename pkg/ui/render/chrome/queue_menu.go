package chrome

import (
	"fmt"
	"image/color"
	"strings"

	"loop/pkg/ui/style"
)

// QueueMenuItem is a display snapshot of one entry in the inline overlay panel
// (a queued prompt, todo plan item, or background task).
type QueueMenuItem struct {
	ID     uint64
	Key    string
	Text   string
	Status string
}

// InlinePanelOptions configures the shared bottom-anchored inline overlay panel
// used for both queued prompts and agent todo plans.
type InlinePanelOptions struct {
	Title       string
	Counter     string
	AllowClear  bool
	AllowDelete bool
}

// QueueMenuHoverKind identifies which element inside the inline queue panel is hovered.
type QueueMenuHoverKind uint8

const (
	QueueMenuHoverNone QueueMenuHoverKind = iota
	QueueMenuHoverClose
	QueueMenuHoverClear
	QueueMenuHoverRow
	QueueMenuHoverDelete
)

// QueueMenuHover describes the active pointer hover inside the inline queue panel.
type QueueMenuHover struct {
	Kind  QueueMenuHoverKind
	Index int
}

// QueueMenuRowHit stores the 1-based column range of the [×] delete button on a row.
type QueueMenuRowHit struct {
	RowOffset   int // 0-based offset within rendered panel rows (header is 0, first item is 1)
	Index       int // 0-based index into items
	ItemID      uint64
	ItemKey     string
	DelStartCol int
	DelEndCol   int
}

// QueueMenuLayout captures rendered panel lines and 1-based horizontal hitboxes.
type QueueMenuLayout struct {
	Rows          []string
	VisibleStart  int
	VisibleCount  int
	ClearStartCol int
	ClearEndCol   int
	CloseStartCol int
	CloseEndCol   int
	RowHits       []QueueMenuRowHit
}

func inlinePanelStatusMark(status string, theme style.UITheme) (mark string, fg color.Color, mutedText bool) {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed", "done":
		return "✓", theme.Success, true
	case "in_progress", "running":
		return "◌", theme.Highlight, false
	case "blocked", "limit_reached":
		return "!", theme.Warning, false
	case "unverified":
		return "?", theme.Warning, false
	case "failed":
		return "✗", theme.Error, false
	case "cancelled", "killed":
		return "-", theme.TextMuted, true
	default:
		return "○", theme.TextMuted, false
	}
}

// RenderQueueMenuRows renders the inline bottom-anchored queue overlay panel
// matching the slash-command menu visual style, capped to maxVisible items so
// the panel occupies at most half the chat viewport and scrolls smoothly.
func RenderQueueMenuRows(
	items []QueueMenuItem,
	selected, scrollOffset, width, maxVisible int,
	hover QueueMenuHover,
	theme style.UITheme,
) QueueMenuLayout {
	return RenderInlinePanelRows(items, selected, scrollOffset, width, maxVisible, hover, InlinePanelOptions{
		Title:       "queue",
		AllowClear:  true,
		AllowDelete: true,
	}, theme)
}

// RenderInlinePanelRows renders the shared bottom-anchored inline overlay panel
// for queued prompts and agent todo plans, capped to maxVisible items.
func RenderInlinePanelRows(
	items []QueueMenuItem,
	selected, scrollOffset, width, maxVisible int,
	hover QueueMenuHover,
	opts InlinePanelOptions,
	theme style.UITheme,
) QueueMenuLayout {
	if len(items) == 0 || width <= 8 || maxVisible <= 0 {
		return QueueMenuLayout{}
	}
	available := max(1, width-1)
	visibleCount := min(len(items), maxVisible)
	selected = min(max(0, selected), len(items)-1)

	visibleStart := scrollOffset
	if visibleStart > selected {
		visibleStart = selected
	}
	if selected >= visibleStart+visibleCount {
		visibleStart = selected - visibleCount + 1
	}
	maxStart := max(0, len(items)-visibleCount)
	visibleStart = min(max(0, visibleStart), maxStart)

	borderStyle := style.NewStyle().Foreground(theme.Border)
	headerLabelStyle := style.NewStyle().Foreground(theme.Highlight).Bold(true)
	counterStyle := style.NewStyle().Foreground(theme.TextMuted)
	delStyle := style.NewStyle().Foreground(theme.Error)
	delSelStyle := style.NewStyle().Foreground(theme.Error).Bold(true)
	delHoverStyle := hoverButtonStyle(theme, theme.Error)
	closeStyle := style.NewStyle().Foreground(theme.TextMuted)
	closeHoverStyle := hoverButtonStyle(theme, theme.Primary)

	var counterRaw string
	if custom := strings.TrimSpace(opts.Counter); custom != "" {
		if len(items) > visibleCount {
			counterRaw = fmt.Sprintf(" %d-%d/%d · %s ", visibleStart+1, visibleStart+visibleCount, len(items), custom)
		} else {
			counterRaw = fmt.Sprintf(" %s ", custom)
		}
	} else if len(items) > visibleCount {
		counterRaw = fmt.Sprintf(" %d-%d/%d ", visibleStart+1, visibleStart+visibleCount, len(items))
	} else {
		counterRaw = fmt.Sprintf(" %d ", len(items))
	}

	title := strings.TrimSpace(opts.Title)
	if title == "" {
		title = "queue"
	}
	leftPrefixPlain := "─── " + title + " "
	leftPrefixRendered := borderStyle.Render("─── ") + headerLabelStyle.Render(title) + " "

	clearPlain := "[clear all]"
	closePlain := "[close]"
	clearRendered := delStyle.Render(clearPlain)
	if hover.Kind == QueueMenuHoverClear {
		clearRendered = delHoverStyle.Render(clearPlain)
	}
	closeRendered := closeStyle.Render(closePlain)
	if hover.Kind == QueueMenuHoverClose {
		closeRendered = closeHoverStyle.Render(closePlain)
	}

	layout := QueueMenuLayout{
		VisibleStart: visibleStart,
		VisibleCount: visibleCount,
	}

	// Build header line:
	//   queue: ─── queue ────── 1-5/9 ─ [clear all] ─ [close] ───
	//   todo:  ─── todo ────────────── 3/7 ─ [close] ───
	leftW := style.CellWidth(leftPrefixPlain)
	counterW := style.CellWidth(counterRaw)
	clearW := style.CellWidth(clearPlain)
	closeW := style.CellWidth(closePlain)
	tailW := 4 // " ───"
	sepW := 3  // " ─ "

	var headerLine string
	compactRightW := closeW + tailW
	if opts.AllowClear {
		fullRightW := counterW + sepW + clearW + sepW + closeW + tailW
		if available >= leftW+fullRightW+1 {
			midDashes := available - leftW - fullRightW
			col := leftW + midDashes + counterW + sepW + 1
			layout.ClearStartCol = col
			layout.ClearEndCol = col + clearW - 1
			closeCol := col + clearW + sepW
			layout.CloseStartCol = closeCol
			layout.CloseEndCol = closeCol + closeW - 1
			headerLine = leftPrefixRendered +
				borderStyle.Render(strings.Repeat("─", midDashes)) +
				counterStyle.Render(counterRaw) +
				borderStyle.Render(" ─ ") +
				clearRendered +
				borderStyle.Render(" ─ ") +
				closeRendered +
				borderStyle.Render(" ───")
		} else if available >= leftW+clearW+sepW+closeW+tailW+1 {
			midDashes := available - leftW - (clearW + sepW + closeW + tailW)
			col := leftW + midDashes + 1
			layout.ClearStartCol = col
			layout.ClearEndCol = col + clearW - 1
			closeCol := col + clearW + sepW
			layout.CloseStartCol = closeCol
			layout.CloseEndCol = closeCol + closeW - 1
			headerLine = leftPrefixRendered +
				borderStyle.Render(strings.Repeat("─", midDashes)) +
				clearRendered +
				borderStyle.Render(" ─ ") +
				closeRendered +
				borderStyle.Render(" ───")
		} else if available >= leftW+compactRightW+1 {
			midDashes := available - leftW - compactRightW
			closeCol := leftW + midDashes + 1
			layout.CloseStartCol = closeCol
			layout.CloseEndCol = closeCol + closeW - 1
			headerLine = leftPrefixRendered +
				borderStyle.Render(strings.Repeat("─", midDashes)) +
				closeRendered +
				borderStyle.Render(" ───")
		} else {
			headerLine = borderStyle.Render(style.TruncateCells(leftPrefixPlain+strings.Repeat("─", available), available))
		}
	} else {
		counterCloseW := counterW + sepW + closeW + tailW
		if available >= leftW+counterCloseW+1 {
			midDashes := available - leftW - counterCloseW
			closeCol := leftW + midDashes + counterW + sepW + 1
			layout.CloseStartCol = closeCol
			layout.CloseEndCol = closeCol + closeW - 1
			headerLine = leftPrefixRendered +
				borderStyle.Render(strings.Repeat("─", midDashes)) +
				counterStyle.Render(counterRaw) +
				borderStyle.Render(" ─ ") +
				closeRendered +
				borderStyle.Render(" ───")
		} else if available >= leftW+compactRightW+1 {
			midDashes := available - leftW - compactRightW
			closeCol := leftW + midDashes + 1
			layout.CloseStartCol = closeCol
			layout.CloseEndCol = closeCol + closeW - 1
			headerLine = leftPrefixRendered +
				borderStyle.Render(strings.Repeat("─", midDashes)) +
				closeRendered +
				borderStyle.Render(" ───")
		} else {
			headerLine = borderStyle.Render(style.TruncateCells(leftPrefixPlain+strings.Repeat("─", available), available))
		}
	}

	selIndicatorStyle := style.NewStyle().Foreground(theme.Primary).Bold(true)
	selTextStyle := style.NewStyle().Foreground(theme.Primary).Bold(true)
	textStyle := style.NewStyle().Foreground(theme.Text)
	mutedTextStyle := style.NewStyle().Foreground(theme.TextMuted)
	hoverRowTextStyle := style.NewStyle().Foreground(theme.Text).Underline(true)
	numStyle := style.NewStyle().Foreground(theme.TextMuted)
	selNumStyle := style.NewStyle().Foreground(theme.Primary).Bold(true)

	rows := make([]string, 0, visibleCount+1)
	rows = append(rows, headerLine)
	rowHits := make([]QueueMenuRowHit, 0, visibleCount)

	delPlain := "[×]"
	delW := style.CellWidth(delPlain)
	rightEdge := available

	for i := 0; i < visibleCount; i++ {
		idx := visibleStart + i
		it := items[idx]
		isSelected := idx == selected
		isRowHover := hover.Kind == QueueMenuHoverRow && hover.Index == idx
		isDelHover := opts.AllowDelete && hover.Kind == QueueMenuHoverDelete && hover.Index == idx

		prefixPlain := "  "
		prefixRendered := "  "
		if isSelected {
			prefixPlain = "▹ "
			prefixRendered = selIndicatorStyle.Render("▹ ")
		} else if isRowHover {
			prefixPlain = "· "
			prefixRendered = numStyle.Render("· ")
		}

		statusPlain := ""
		statusRendered := ""
		mutedText := false
		if strings.TrimSpace(it.Status) != "" {
			mark, markColor, isMuted := inlinePanelStatusMark(it.Status, theme)
			mutedText = isMuted
			statusPlain = mark + " "
			markStyle := style.NewStyle().Foreground(markColor)
			if mark == "✓" || mark == "◌" {
				markStyle = markStyle.Bold(true)
			}
			statusRendered = markStyle.Render(mark) + " "
		}

		numPlain := fmt.Sprintf("%d. ", idx+1)
		numRendered := numStyle.Render(numPlain)
		if isSelected {
			numRendered = selNumStyle.Render(numPlain)
		}

		clean := strings.Join(strings.Fields(style.SanitizeTerminalText(it.Text)), " ")
		if clean == "" {
			clean = "(empty)"
		}

		leadW := style.CellWidth(prefixPlain) + style.CellWidth(statusPlain) + style.CellWidth(numPlain)
		textBudget := max(4, rightEdge-leadW)
		if opts.AllowDelete {
			textBudget = max(4, rightEdge-leadW-delW-2)
		}
		displayText := clean
		if style.CellWidth(displayText) > textBudget {
			if textBudget > 1 {
				displayText = style.TruncateCells(displayText, textBudget-1) + "…"
			} else {
				displayText = style.TruncateCells(displayText, textBudget)
			}
		}

		renderedText := textStyle.Render(displayText)
		if isSelected {
			renderedText = selTextStyle.Render(displayText)
		} else if isRowHover {
			renderedText = hoverRowTextStyle.Render(displayText)
		} else if mutedText {
			renderedText = mutedTextStyle.Render(displayText)
		}

		hit := QueueMenuRowHit{
			RowOffset: i + 1,
			Index:     idx,
			ItemID:    it.ID,
			ItemKey:   it.Key,
		}
		if opts.AllowDelete {
			textW := style.CellWidth(displayText)
			gap := max(2, rightEdge-leadW-textW-delW)
			renderedDel := delStyle.Render(delPlain)
			if isDelHover {
				renderedDel = delHoverStyle.Render(delPlain)
			} else if isSelected {
				renderedDel = delSelStyle.Render(delPlain)
			}
			rows = append(rows, prefixRendered+statusRendered+numRendered+renderedText+strings.Repeat(" ", gap)+renderedDel)
			delStart := leadW + textW + gap + 1
			hit.DelStartCol = delStart
			hit.DelEndCol = delStart + delW - 1
		} else {
			rows = append(rows, prefixRendered+statusRendered+numRendered+renderedText)
		}
		rowHits = append(rowHits, hit)
	}

	layout.Rows = rows
	layout.RowHits = rowHits
	return layout
}
