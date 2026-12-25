package chrome

import (
	"fmt"
	"strings"

	"github.com/gni/loop/pkg/ui/slash"
	"github.com/gni/loop/pkg/ui/style"
)

type SlashCommandItem = slash.Item

// RenderSlashMenuRows renders the inline slash-command dropdown rows with static
// command and description columns separated by a fixed divider.
func RenderSlashMenuRows(
	items []SlashCommandItem,
	headerTitle string,
	selected, scrollOffset, width, maxVisible int,
	theme style.UITheme,
) (rows []string, visibleStart, visibleCount int) {
	if len(items) == 0 || width <= 4 || maxVisible <= 0 {
		return nil, 0, 0
	}
	available := max(1, width-1)
	visibleCount = min(len(items), maxVisible)
	selected = min(max(0, selected), len(items)-1)

	visibleStart = min(scrollOffset, selected)
	if selected >= visibleStart+visibleCount {
		visibleStart = selected - visibleCount + 1
	}
	maxStart := max(0, len(items)-visibleCount)
	visibleStart = min(max(0, visibleStart), maxStart)

	modalBg, selectedBg, modalBorder := ModalSurfaceColors(theme)
	borderStyle := style.NewStyle().Foreground(modalBorder)
	headerLabelStyle := style.NewStyle().Foreground(theme.Primary).Bold(true)
	counterStyle := style.NewStyle().Foreground(theme.TextMuted)

	if headerTitle == "" {
		headerTitle = "/commands"
	}
	var counterRaw string
	if len(items) > visibleCount {
		counterRaw = fmt.Sprintf(" %d-%d/%d ", visibleStart+1, visibleStart+visibleCount, len(items))
	} else {
		counterRaw = fmt.Sprintf(" %d ", len(items))
	}

	// Fixed column widths based solely on terminal width so scrolling never shifts columns.
	// Layout per item row:
	//   [2 cells: "▹ " / "  "] [cmdColWidth cells] [3 cells: " │ "] [descWidth cells]
	// Total up to divider '│' is (2 + cmdColWidth + 1) = cmdColWidth + 3 cells,
	// placing '│' and header '┬' at exact 1-based column (cmdColWidth + 4).
	showDivider := available >= 36
	var cmdColWidth, descWidth int
	if showDivider {
		cmdColWidth = min(26, max(16, available*30/100))
		if cmdColWidth > available-14 {
			cmdColWidth = max(12, available-14)
		}
		descWidth = max(0, available-cmdColWidth-5)
	} else {
		cmdColWidth = max(1, available-2)
		descWidth = 0
	}

	var headerLine string
	if showDivider {
		leftSpan := cmdColWidth + 3 // cells before '┬'
		leftLabel := style.TruncateCells(headerTitle, max(1, leftSpan-6))
		leftText := "─── " + leftLabel + " "
		leftDash := max(1, leftSpan-style.CellWidth(leftText))
		leftSection := borderStyle.Render("─── ") + headerLabelStyle.Render(leftLabel) + " " +
			borderStyle.Render(strings.Repeat("─", leftDash))

		rightSpan := max(0, available-leftSpan-1) // cells after '┬'
		descLabel := "description"
		descPrefix := "─── " + descLabel + " "
		counterW := style.CellWidth(counterRaw)
		tailDashes := 3
		if rightSpan >= style.CellWidth(descPrefix)+counterW+tailDashes+1 {
			midDash := rightSpan - style.CellWidth(descPrefix) - counterW - tailDashes
			rightSection := borderStyle.Render("─── ") + headerLabelStyle.Render(descLabel) + " " +
				borderStyle.Render(strings.Repeat("─", midDash)) +
				counterStyle.Render(counterRaw) +
				borderStyle.Render(strings.Repeat("─", tailDashes))
			headerLine = leftSection + borderStyle.Render("┬") + rightSection
		} else if rightSpan >= counterW+tailDashes+1 {
			midDash := rightSpan - counterW - tailDashes
			rightSection := borderStyle.Render(strings.Repeat("─", midDash)) +
				counterStyle.Render(counterRaw) +
				borderStyle.Render(strings.Repeat("─", tailDashes))
			headerLine = leftSection + borderStyle.Render("┬") + rightSection
		} else {
			headerLine = leftSection + borderStyle.Render("┬"+strings.Repeat("─", rightSpan))
		}
	} else {
		leftRaw := "─── " + headerTitle + " "
		leftW := style.CellWidth(leftRaw)
		rightW := style.CellWidth(counterRaw) + 3
		if available > leftW+rightW+1 {
			midDashes := strings.Repeat("─", available-leftW-rightW)
			headerLine = borderStyle.Render("─── ") + headerLabelStyle.Render(headerTitle) + " " +
				borderStyle.Render(midDashes) + counterStyle.Render(counterRaw) + borderStyle.Render("───")
		} else {
			headerLine = borderStyle.Render(style.TruncateCells(leftRaw+strings.Repeat("─", available), available))
		}
	}

	window := items[visibleStart : visibleStart+visibleCount]

	selIndicatorStyle := style.NewStyle().Foreground(theme.Primary).Bold(true)
	selCmdStyle := style.NewStyle().Foreground(theme.Primary).Bold(true)
	selArgsStyle := style.NewStyle().Foreground(theme.TextMuted)
	selDescStyle := style.NewStyle().Foreground(theme.Text)

	cmdStyle := style.NewStyle().Foreground(theme.Text)
	argsStyle := style.NewStyle().Foreground(theme.TextMuted)
	descStyle := style.NewStyle().Foreground(theme.TextMuted)
	divider := borderStyle.Render(" │ ")

	rows = make([]string, 0, visibleCount+2)
	rows = append(rows, PaintModalRow(headerLine, available, modalBg))

	for i, it := range window {
		isSelected := visibleStart+i == selected
		rowBg := modalBg
		prefix := "  "
		cStyle, aStyle, dStyle := cmdStyle, argsStyle, descStyle
		if isSelected {
			rowBg = selectedBg
			prefix = selIndicatorStyle.Render("▹ ")
			cStyle, aStyle, dStyle = selCmdStyle, selArgsStyle, selDescStyle
		}

		name := it.Name
		rawCmdW := style.CellWidth(name)
		var cmdPart string
		if rawCmdW > cmdColWidth {
			truncated := style.TruncateCells(name, max(1, cmdColWidth))
			cmdPart = cStyle.Render(truncated)
			rawCmdW = style.CellWidth(truncated)
		} else {
			cmdPart = cStyle.Render(name)
			if it.Args != "" {
				rem := cmdColWidth - rawCmdW - 1
				if rem >= style.CellWidth(it.Args) {
					cmdPart += " " + aStyle.Render(it.Args)
					rawCmdW += 1 + style.CellWidth(it.Args)
				} else if rem >= 4 {
					truncArgs := style.TruncateCells(it.Args, rem)
					cmdPart += " " + aStyle.Render(truncArgs)
					rawCmdW += 1 + style.CellWidth(truncArgs)
				}
			}
		}

		if !showDivider {
			rows = append(rows, PaintModalRow(prefix+cmdPart, available, rowBg))
			continue
		}

		pad := ""
		if padCells := cmdColWidth - rawCmdW; padCells > 0 {
			pad = strings.Repeat(" ", padCells)
		}

		descPart := ""
		if descWidth > 2 && it.Description != "" {
			desc := style.SanitizeTerminalText(it.Description)
			if style.CellWidth(desc) > descWidth {
				desc = style.TruncateCells(desc, max(1, descWidth))
			}
			descPart = dStyle.Render(desc)
		}

		rows = append(rows, PaintModalRow(prefix+cmdPart+pad+divider+descPart, available, rowBg))
	}

	var footerLine string
	if showDivider {
		leftSpan := cmdColWidth + 3
		rightSpan := max(0, available-leftSpan-1)
		footerLine = borderStyle.Render(strings.Repeat("─", leftSpan) + "┴" + strings.Repeat("─", rightSpan))
	} else {
		footerLine = borderStyle.Render(strings.Repeat("─", available))
	}
	rows = append(rows, PaintModalRow(footerLine, available, modalBg))
	return rows, visibleStart, visibleCount
}
