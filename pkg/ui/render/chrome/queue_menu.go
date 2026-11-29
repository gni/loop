package chrome

import (
	"fmt"
	"strings"

	"loop/pkg/ui/style"
)

// QueueMenuItem is a display snapshot of one queued prompt in the inline queue panel.
type QueueMenuItem struct {
	ID   uint64
	Text string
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

// RenderQueueMenuRows renders the inline bottom-anchored queue overlay panel
// matching the slash-command menu visual style, capped to maxVisible items so
// the panel occupies at most half the chat viewport and scrolls smoothly.
func RenderQueueMenuRows(
	items []QueueMenuItem,
	selected, scrollOffset, width, maxVisible int,
	hover QueueMenuHover,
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
	if len(items) > visibleCount {
		counterRaw = fmt.Sprintf(" %d-%d/%d ", visibleStart+1, visibleStart+visibleCount, len(items))
	} else {
		counterRaw = fmt.Sprintf(" %d ", len(items))
	}

	leftPrefixPlain := "─── queue "
	leftPrefixRendered := borderStyle.Render("─── ") + headerLabelStyle.Render("queue") + " "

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

	// Build header line: ─── queue ────── 1-5/9 ─ [clear all] ─ [close] ───
	leftW := style.CellWidth(leftPrefixPlain)
	counterW := style.CellWidth(counterRaw)
	clearW := style.CellWidth(clearPlain)
	closeW := style.CellWidth(closePlain)
	tailW := 4 // " ───"
	sepW := 3  // " ─ "

	var headerLine string
	fullRightW := counterW + sepW + clearW + sepW + closeW + tailW
	compactRightW := closeW + tailW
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

	selIndicatorStyle := style.NewStyle().Foreground(theme.Primary).Bold(true)
	selTextStyle := style.NewStyle().Foreground(theme.Primary).Bold(true)
	textStyle := style.NewStyle().Foreground(theme.Text)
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
		isDelHover := hover.Kind == QueueMenuHoverDelete && hover.Index == idx

		prefixPlain := "  "
		prefixRendered := "  "
		if isSelected {
			prefixPlain = "▹ "
			prefixRendered = selIndicatorStyle.Render("▹ ")
		} else if isRowHover {
			prefixPlain = "· "
			prefixRendered = numStyle.Render("· ")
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

		leadW := style.CellWidth(prefixPlain) + style.CellWidth(numPlain)
		textBudget := max(4, rightEdge-leadW-delW-2)
		displayText := clean
		if style.CellWidth(displayText) > textBudget {
			if textBudget > 1 {
				displayText = style.TruncateCells(displayText, textBudget-1) + "…"
			} else {
				displayText = style.TruncateCells(displayText, textBudget)
			}
		}
		textW := style.CellWidth(displayText)
		gap := max(2, rightEdge-leadW-textW-delW)

		renderedText := textStyle.Render(displayText)
		if isSelected {
			renderedText = selTextStyle.Render(displayText)
		} else if isRowHover {
			renderedText = hoverRowTextStyle.Render(displayText)
		}

		renderedDel := delStyle.Render(delPlain)
		if isDelHover {
			renderedDel = delHoverStyle.Render(delPlain)
		} else if isSelected {
			renderedDel = delSelStyle.Render(delPlain)
		}

		rows = append(rows, prefixRendered+numRendered+renderedText+strings.Repeat(" ", gap)+renderedDel)
		delStart := leadW + textW + gap + 1
		rowHits = append(rowHits, QueueMenuRowHit{
			RowOffset:   i + 1,
			Index:       idx,
			ItemID:      it.ID,
			DelStartCol: delStart,
			DelEndCol:   delStart + delW - 1,
		})
	}

	layout.Rows = rows
	layout.RowHits = rowHits
	return layout
}
