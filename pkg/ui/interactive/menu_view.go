package interactive

import (
	"fmt"
	"strings"

	"github.com/gni/loop/pkg/ui/style"
)

type hitRect struct {
	termRow  int // 1-based terminal row
	startCol int // 1-based inclusive start column
	endCol   int // 1-based inclusive end column
}

func (r hitRect) contains(x, y int) bool {
	return r.termRow > 0 && y == r.termRow && x >= r.startCol && x <= r.endCol
}

type settingRowHit struct {
	hitRect
	valStartCol int // 1-based start column of the value/toggle control
	index       int
}

func collectExtraRows(extraRender func(*strings.Builder), capacity int) []string {
	if extraRender == nil || capacity < 19 {
		return nil
	}
	var extra strings.Builder
	extraRender(&extra)
	rawExtras := strings.Split(strings.TrimRight(extra.String(), "\r\n"), "\n")
	var extras []string
	for i := 0; i < len(rawExtras) && i < 3; i++ {
		extras = append(extras, strings.TrimRight(rawExtras[i], "\r"))
	}
	return extras
}

type settingsLayout struct {
	twoColumns bool
	rows       int
	pageSize   int
	hits       []settingRowHit
}

func compactSettingCell(item *SettingItem, selected bool, width, labelCol, leaderGap int, theme style.UITheme) (string, int) {
	marker := "  "
	tint := theme.Text
	if selected {
		marker = "› "
		tint = theme.Primary
	}
	name := MenuDisplayText(item.Name)
	if labelCol > 0 && style.CellWidth(name) > labelCol {
		name = style.TruncateCells(name, labelCol)
	}
	nameW := style.CellWidth(name)
	sepCells := max(1, labelCol-nameW+1)
	leaderLen := 0
	if leaderGap > 0 {
		leaderLen = max(1, (labelCol-nameW)+leaderGap)
		sepCells = 1 + leaderLen + 1
	}
	valOffset := 2 + nameW + sepCells
	valMax := min(max(4, width-valOffset), 60)
	valFormatted := FormatSettingValueControl(item, selected, valMax, theme)
	prefix := style.NewStyle().Foreground(tint).Bold(selected).Render(marker + name)
	if valFormatted == "" {
		return prefix, valOffset + 1
	}
	if leaderLen > 0 {
		leader := style.NewStyle().Foreground(theme.Border).Render(strings.Repeat("·", leaderLen))
		return prefix + " " + leader + " " + valFormatted, valOffset + 1
	}
	return prefix + strings.Repeat(" ", sepCells) + valFormatted, valOffset + 1
}

// Reserve header, details and controls before assigning rows to settings.
// Compositor clipping prevents auto-wrap and scroll artifacts on redraw.
func renderSettingsMenuRows(title, query string, items []*SettingItem, selected, width, height int, theme style.UITheme, extraRender func(*strings.Builder)) ([]string, settingsLayout) {
	width = max(1, width-1)
	capacity := max(1, height)
	layout := settingsLayout{rows: len(items), pageSize: 1}
	titleStyle := style.NewStyle().Foreground(theme.Primary).Bold(true)
	muted := style.NewStyle().Foreground(theme.TextMuted)
	if width < 17 || capacity < 5 {
		return []string{style.TruncateCells("Resize; Esc saves", width)}, layout
	}
	position := "0/0"
	if len(items) > 0 {
		position = fmt.Sprintf("%d/%d", selected+1, len(items))
	}
	titleWidth := max(1, width-style.CellWidth(position)-2)
	heading := style.TruncateCells(title, titleWidth)
	header := titleStyle.Render(heading) + strings.Repeat(" ", max(1, width-style.CellWidth(heading)-style.CellWidth(position))) + muted.Render(position)
	search := "type to search"
	if query != "" {
		search = query
	}
	rows := []string{header, muted.Render("/ " + search)}
	detailRows := 0
	if capacity >= 10 {
		detailRows = 2
	}
	var extras []string
	if title != "endpoint providers config" {
		extras = collectExtraRows(extraRender, capacity)
	}
	visible := max(1, capacity-len(rows)-2-detailRows-len(extras))
	layout.twoColumns = title != "endpoint providers config" && title != "subagents orchestration & profiles" && title != modelPricingMenuTitle && width >= 100 && capacity >= 13 && len(items) > 1
	if layout.twoColumns {
		layout.rows = (len(items) + 1) / 2
	}
	layout.pageSize = visible
	if len(items) == 0 {
		rows = append(rows, muted.Render("No matching settings"))
	} else if layout.twoColumns {
		colWidth := (width - 3) / 2
		selectedRow := selected % layout.rows
		start := min(max(0, selectedRow-visible+1), max(0, layout.rows-visible))
		for i := start; i < layout.rows && i < start+visible; i++ {
			termRow := len(rows) + 1 // 1-based
			left := FormatMenuCell(items[i], i == selected, colWidth, theme)
			keyColW := min(max(colWidth-16, 14), 26)
			layout.hits = append(layout.hits, settingRowHit{
				hitRect:     hitRect{termRow: termRow, startCol: 1, endCol: colWidth},
				valStartCol: keyColW + 3,
				index:       i,
			})
			right := ""
			if i+layout.rows < len(items) {
				right = FormatMenuCell(items[i+layout.rows], i+layout.rows == selected, colWidth, theme)
				rightStart := colWidth + 4
				layout.hits = append(layout.hits, settingRowHit{
					hitRect:     hitRect{termRow: termRow, startCol: rightStart, endCol: width},
					valStartCol: rightStart + keyColW + 2,
					index:       i + layout.rows,
				})
			}
			rows = append(rows, PadAnsiCell(style.TruncateCells(left, colWidth), colWidth)+muted.Render(" │ ")+right)
		}
	} else {
		labelCol, leaderGap := settingLabelColumn(items, false, max(1, width-2))
		start := min(max(0, selected-visible+1), max(0, len(items)-visible))
		for i := start; i < len(items) && i < start+visible; i++ {
			termRow := len(rows) + 1 // 1-based
			line, valStart := compactSettingCell(items[i], i == selected, width, labelCol, leaderGap, theme)
			layout.hits = append(layout.hits, settingRowHit{
				hitRect:     hitRect{termRow: termRow, startCol: 1, endCol: width},
				valStartCol: valStart,
				index:       i,
			})
			rows = append(rows, line)
		}
	}
	// Keep the footer in a stable position while filtering or changing settings.
	for len(rows) < capacity-2-detailRows-len(extras) {
		rows = append(rows, "")
	}
	if detailRows > 0 {
		description, value := "", ""
		if len(items) > 0 {
			description = MenuDisplayText(items[selected].Description)
			value = MenuDisplayText(items[selected].Value())
		}
		rows = append(rows, muted.Render(description), muted.Render("Value: ")+style.NewStyle().Foreground(theme.Text).Render(value))
	}
	rows = append(rows, extras...)
	controls := "↑↓ move · Enter/click edit · ←→/Space cycle"
	footer := "Type to search · PgUp/PgDn page · Home/End · Esc save"
	if width < 55 {
		controls = "↑↓ move · Enter edit"
		footer = "Type search · Esc save"
	}
	if width < 25 {
		controls = "↑↓ Enter · Space"
		footer = "Type search · Esc"
	}
	rows = append(rows, muted.Render(controls), muted.Render(footer))
	return rows[:min(len(rows), capacity)], layout
}
