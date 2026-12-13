package interactive

import (
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"unicode"
	"unicode/utf8"

	"loop/pkg/terminal"
	"loop/pkg/ui/screen"
	"loop/pkg/ui/style"
)

// SettingCategory groups related settings into a navigable, clickable tab.
type SettingCategory struct {
	ID          string
	Label       string
	Description string
	Items       func() []*SettingItem
	ExtraRender func(buf *strings.Builder)
}

type tabHit struct {
	termRow  int // 1-based terminal row
	startCol int // 1-based inclusive start column
	endCol   int // 1-based inclusive end column
	index    int
}

type categorizedLayout struct {
	pageSize    int
	tabHits     []tabHit
	rowHits     []settingRowHit
	closeHit    tabHit
	clearSearch tabHit
}

// RunCategorizedSettingsLoop renders an intuitive, categorized settings UI with:
//   - Keyboard-only navigation: Tab/Shift+Tab for categories, Up/Down for items,
//     Left/Right or Space for inline toggle/option stepping, Enter to pick/edit.
//   - Full mouse support: click category tabs, click items/toggles, scroll wheel,
//     and click [Esc save] to save and exit.
//   - Instant cross-category search simply by typing.
func RunCategorizedSettingsLoop(
	rlInput io.Reader,
	rlOutput io.Writer,
	resolveTheme func() style.UITheme,
	title string,
	categories []SettingCategory,
	initialCategoryID string,
) error {
	if len(categories) == 0 {
		return nil
	}

	activeCat := 0
	if target := strings.TrimSpace(initialCategoryID); target != "" {
		for i, cat := range categories {
			if strings.EqualFold(cat.ID, target) || strings.EqualFold(cat.Label, target) {
				activeCat = i
				break
			}
		}
	}

	selectedByCat := make([]int, len(categories))
	searchQuery := ""
	searchSelected := 0
	noticeText := ""
	noticeIsError := false

	sr, closeSR := modalSessionReader(rlInput)
	defer closeSR()

	sigChan := make(chan os.Signal, 1)
	terminal.NotifyResize(sigChan)
	defer signal.Stop(sigChan)

	comp := screen.NewCompositor(80, 24)

	collectVisible := func() ([]*SettingItem, bool) {
		query := strings.ToLower(strings.TrimSpace(searchQuery))
		if query == "" {
			if categories[activeCat].Items == nil {
				return nil, false
			}
			raw := categories[activeCat].Items()
			out := make([]*SettingItem, 0, len(raw))
			for _, it := range raw {
				if it == nil || it.SearchOnly {
					continue
				}
				out = append(out, it)
			}
			return out, false
		}
		seen := make(map[string]bool)
		var out []*SettingItem
		for _, cat := range categories {
			if cat.Items == nil {
				continue
			}
			for _, it := range cat.Items() {
				if it == nil || seen[it.ID] {
					continue
				}
				valStr := ""
				if it.Value != nil {
					valStr = it.Value()
				}
				if strings.Contains(strings.ToLower(it.ID), query) ||
					strings.Contains(strings.ToLower(it.Name), query) ||
					strings.Contains(strings.ToLower(valStr), query) ||
					strings.Contains(strings.ToLower(it.Description), query) ||
					strings.Contains(strings.ToLower(cat.Label), query) {
					seen[it.ID] = true
					if it.Category == "" {
						it.Category = cat.Label
					}
					out = append(out, it)
				}
			}
		}
		return out, true
	}

	getSelected := func(searching bool, count int) int {
		if count <= 0 {
			return 0
		}
		if searching {
			searchSelected = max(0, min(searchSelected, count-1))
			return searchSelected
		}
		selectedByCat[activeCat] = max(0, min(selectedByCat[activeCat], count-1))
		return selectedByCat[activeCat]
	}

	setSelected := func(searching bool, idx int) {
		if searching {
			searchSelected = idx
		} else {
			selectedByCat[activeCat] = idx
		}
	}

	for {
		theme := style.GetTheme("dark")
		if resolveTheme != nil {
			theme = resolveTheme()
		}

		items, searching := collectVisible()
		selectedIdx := getSelected(searching, len(items))

		termW, termH := terminal.GetDimensions()
		if termW <= 0 {
			termW = 80
		}
		if termH <= 0 {
			termH = 24
		}

		var extraRender func(*strings.Builder)
		if !searching {
			extraRender = categories[activeCat].ExtraRender
		}
		menuRows, layout := renderCategorizedSettingsRows(
			title,
			categories,
			activeCat,
			searchQuery,
			searching,
			items,
			selectedIdx,
			noticeText,
			noticeIsError,
			termW,
			termH,
			theme,
			extraRender,
		)
		if err := FlushMenuScreen(comp, rlOutput, termW, termH, menuRows, screen.FlushOptions{}); err != nil {
			return err
		}

		keyData, resized, readErr := sr.ReadKeyOrResize(sigChan)
		if readErr != nil {
			return readErr
		}
		if resized {
			terminal.RefreshDimensions()
			continue
		}
		if AppendPastedQuery(keyData, &searchQuery, maxMenuInputBytes) {
			searchSelected = 0
			noticeText = ""
			continue
		}
		if len(keyData) == 0 {
			continue
		}

		if wheel := MouseWheelDelta(keyData); wheel != 0 {
			if len(items) > 0 {
				next := min(len(items)-1, max(0, selectedIdx+wheel))
				setSelected(searching, next)
			}
			continue
		}

		if clickX, clickY, ok := MouseLeftClick(keyData); ok {
			// Check top-right [Esc save] button.
			if layout.closeHit.termRow > 0 && clickY == layout.closeHit.termRow &&
				clickX >= layout.closeHit.startCol && clickX <= layout.closeHit.endCol {
				return nil
			}
			// Check [×] clear search button.
			if layout.clearSearch.termRow > 0 && clickY == layout.clearSearch.termRow &&
				clickX >= layout.clearSearch.startCol && clickX <= layout.clearSearch.endCol {
				searchQuery = ""
				searchSelected = 0
				noticeText = ""
				continue
			}
			// Check category tab clicks.
			tabClicked := false
			for _, hit := range layout.tabHits {
				if clickY == hit.termRow && clickX >= hit.startCol && clickX <= hit.endCol {
					activeCat = hit.index
					searchQuery = ""
					searchSelected = 0
					noticeText = ""
					tabClicked = true
					break
				}
			}
			if tabClicked {
				continue
			}
			// Check setting row clicks.
			for _, hit := range layout.rowHits {
				if clickY == hit.termRow && clickX >= hit.startCol && clickX <= hit.endCol {
					wasSelected := selectedIdx == hit.index
					setSelected(searching, hit.index)
					selectedIdx = hit.index
					if wasSelected || (hit.valStartCol > 0 && clickX >= hit.valStartCol) {
						item := items[selectedIdx]
						changed, msg, err := item.activate(sr, sigChan, rlOutput, theme)
						comp.Invalidate()
						if err != nil {
							noticeText = err.Error()
							noticeIsError = true
						} else if changed {
							noticeText = msg + " (press Esc or Ctrl+S to save)"
							noticeIsError = false
						}
					} else {
						noticeText = ""
					}
					break
				}
			}
			continue
		}

		if _, _, _, _, isMouse := ParseMouseEvent(keyData); isMouse {
			continue
		}

		key := string(keyData)
		if (termW < 18 || termH < 6) && key != "\x1b" && key != "\x13" && key != "\x03" && key != "\x04" {
			continue
		}

		switch key {
		case "\t": // Tab: next category
			activeCat = (activeCat + 1) % len(categories)
			searchQuery = ""
			searchSelected = 0
			noticeText = ""
			continue
		case "\x1b[Z": // Shift+Tab: previous category
			activeCat = (activeCat - 1 + len(categories)) % len(categories)
			searchQuery = ""
			searchSelected = 0
			noticeText = ""
			continue
		case "\x1b[5~": // PageUp
			setSelected(searching, max(0, selectedIdx-layout.pageSize))
			continue
		case "\x1b[6~": // PageDown
			setSelected(searching, min(max(0, len(items)-1), selectedIdx+layout.pageSize))
			continue
		case "\x1b[H", "\x1bOH", "\x1b[1~", "\x1b[7~": // Home
			setSelected(searching, 0)
			continue
		case "\x1b[F", "\x1bOF", "\x1b[4~", "\x1b[8~": // End
			setSelected(searching, max(0, len(items)-1))
			continue
		case "\x1b[A", "\x1bOA": // Up
			if len(items) > 0 {
				setSelected(searching, (selectedIdx-1+len(items))%len(items))
				noticeText = ""
			}
			continue
		case "\x1b[B", "\x1bOB": // Down
			if len(items) > 0 {
				setSelected(searching, (selectedIdx+1)%len(items))
				noticeText = ""
			}
			continue
		case "\x1b[C", "\x1bOC": // Right: step option/bool, or next category
			if len(items) > 0 && items[selectedIdx].CanStep() {
				if err := items[selectedIdx].StepOption(1); err != nil {
					noticeText = err.Error()
					noticeIsError = true
				} else {
					noticeText = fmt.Sprintf("%s -> %s (press Esc or Ctrl+S to save)", items[selectedIdx].Name, items[selectedIdx].Value())
					noticeIsError = false
				}
				comp.Invalidate()
			} else if !searching {
				activeCat = (activeCat + 1) % len(categories)
				noticeText = ""
			}
			continue
		case "\x1b[D", "\x1bOD": // Left: rewind option/bool, or previous category
			if len(items) > 0 && items[selectedIdx].CanStep() {
				if err := items[selectedIdx].StepOption(-1); err != nil {
					noticeText = err.Error()
					noticeIsError = true
				} else {
					noticeText = fmt.Sprintf("%s -> %s (press Esc or Ctrl+S to save)", items[selectedIdx].Name, items[selectedIdx].Value())
					noticeIsError = false
				}
				comp.Invalidate()
			} else if !searching {
				activeCat = (activeCat - 1 + len(categories)) % len(categories)
				noticeText = ""
			}
			continue
		case "\x13": // Ctrl+S: save and exit
			return nil
		case "\x03", "\x04":
			return ErrSelectionCancelled
		case " ":
			if searchQuery == "" && len(items) > 0 && selectedIdx >= 0 && selectedIdx < len(items) {
				item := items[selectedIdx]
				if item.CanStep() {
					if err := item.StepOption(1); err != nil {
						noticeText = err.Error()
						noticeIsError = true
					} else {
						noticeText = fmt.Sprintf("%s -> %s (press Esc or Ctrl+S to save)", item.Name, item.Value())
						noticeIsError = false
					}
					comp.Invalidate()
					continue
				}
			}
		case "\r", "\n":
			if len(items) > 0 && selectedIdx >= 0 && selectedIdx < len(items) {
				item := items[selectedIdx]
				changed, msg, err := item.activate(sr, sigChan, rlOutput, theme)
				comp.Invalidate()
				if err != nil {
					noticeText = err.Error()
					noticeIsError = true
				} else if changed {
					noticeText = msg + " (press Esc or Ctrl+S to save)"
					noticeIsError = false
				}
			}
			continue
		case "\x1b":
			if searchQuery != "" {
				searchQuery = ""
				searchSelected = 0
				noticeText = ""
				continue
			}
			return nil
		case "\x7f", "\x08":
			if len(searchQuery) > 0 {
				_, size := utf8.DecodeLastRuneInString(searchQuery)
				searchQuery = searchQuery[:len(searchQuery)-size]
				searchSelected = 0
				noticeText = ""
			}
			continue
		}

		if keyData[0] != 27 {
			added := false
			for i := 0; i < len(keyData); {
				r, size := utf8.DecodeRune(keyData[i:])
				if r == utf8.RuneError && size == 1 {
					i++
					continue
				}
				if r >= 32 && r != 127 && !unicode.IsControl(r) && len(searchQuery)+size <= maxMenuInputBytes {
					searchQuery += string(r)
					added = true
				}
				i += size
			}
			if added {
				searchSelected = 0
				noticeText = ""
			}
		}
	}
}

func renderCategorizedSettingsRows(
	title string,
	categories []SettingCategory,
	activeCat int,
	query string,
	searching bool,
	items []*SettingItem,
	selected int,
	noticeText string,
	noticeIsError bool,
	width, height int,
	theme style.UITheme,
	extraRender func(*strings.Builder),
) ([]string, categorizedLayout) {
	availW := max(1, width-1)
	capacity := max(1, height)
	layout := categorizedLayout{pageSize: 1}

	titleStyle := style.NewStyle().Foreground(theme.Primary).Bold(true)
	muted := style.NewStyle().Foreground(theme.TextMuted)
	borderStyle := style.NewStyle().Foreground(theme.Border)
	textStyle := style.NewStyle().Foreground(theme.Text)

	if availW < 18 || capacity < 6 {
		return []string{style.TruncateCells("Resize; Esc saves", availW)}, layout
	}

	// Row 1: Header + clickable [Esc save] button.
	closeLabel := "[Esc save]"
	if availW < 36 {
		closeLabel = "[Esc]"
	}
	closeW := style.CellWidth(closeLabel)
	headingMax := max(1, availW-closeW-2)
	heading := style.TruncateCells(title, headingMax)
	headerGap := max(1, availW-style.CellWidth(heading)-closeW)
	closeStartCol := style.CellWidth(heading) + headerGap + 1
	layout.closeHit = tabHit{
		termRow:  1,
		startCol: closeStartCol,
		endCol:   closeStartCol + closeW - 1,
	}
	headerRow := titleStyle.Render(heading) + strings.Repeat(" ", headerGap) + muted.Render(closeLabel)

	// Row 2: Clickable category tab bar (windowed gracefully on narrow screens).
	tabRow, tabHits := renderCategoryTabBar(categories, activeCat, searching, availW, 2, theme)
	layout.tabHits = tabHits

	// Row 3: Thin divider.
	divider := borderStyle.Render(strings.Repeat("─", availW))

	// Row 4: Search bar + item counter.
	posText := "0/0"
	if len(items) > 0 {
		if searching {
			posText = fmt.Sprintf("%d/%d matches", selected+1, len(items))
		} else {
			posText = fmt.Sprintf("%d/%d", selected+1, len(items))
		}
	}
	posW := style.CellWidth(posText)
	var searchLeft string
	if query == "" {
		placeholder := " / type to search all categories"
		if availW < 48 {
			placeholder = " / search"
		}
		searchLeft = muted.Render(style.TruncateCells(placeholder, max(1, availW-posW-2)))
	} else {
		clearBtn := " [×]"
		clearW := style.CellWidth(clearBtn)
		maxQ := max(1, availW-posW-clearW-5)
		qText := style.TruncateCells(MenuDisplayText(query), maxQ)
		prefix := " / "
		searchLeft = muted.Render(prefix) + textStyle.Render(qText) + muted.Render(clearBtn)
		clearStart := style.CellWidth(prefix) + style.CellWidth(qText) + 2
		layout.clearSearch = tabHit{
			termRow:  4,
			startCol: clearStart,
			endCol:   clearStart + clearW - 2,
		}
	}
	searchLeftW := style.CellWidth(searchLeft)
	searchGap := max(1, availW-searchLeftW-posW)
	searchRow := searchLeft + strings.Repeat(" ", searchGap) + muted.Render(posText)

	rows := []string{headerRow, tabRow, divider, searchRow}

	// Optional bottom extras (e.g. Appearance live palette & syntax preview).
	var extras []string
	if extraRender != nil && capacity >= 19 {
		var extra strings.Builder
		extraRender(&extra)
		rawExtras := strings.Split(strings.TrimRight(extra.String(), "\r\n"), "\n")
		for i := 0; i < len(rawExtras) && i < 3; i++ {
			extras = append(extras, strings.TrimRight(rawExtras[i], "\r"))
		}
	}

	detailRows := 0
	if capacity >= 12 {
		detailRows = 3 // bottom divider + description/notice + value/category line
	}
	footerRows := 1
	visible := max(1, capacity-len(rows)-detailRows-len(extras)-footerRows)
	layout.pageSize = visible

	if len(items) == 0 {
		rows = append(rows, muted.Render("  No matching settings"))
	} else {
		labelCol, leaderGap := settingLabelColumn(items, searching, max(1, availW-3))
		start := min(max(0, selected-visible+1), max(0, len(items)-visible))
		end := min(len(items), start+visible)
		for i := start; i < end; i++ {
			termRow := len(rows) + 1 // 1-based
			line, valStartCol := formatCategorizedSettingRow(items[i], i == selected, searching, availW, labelCol, leaderGap, theme)
			layout.rowHits = append(layout.rowHits, settingRowHit{
				termRow:     termRow,
				startCol:    1,
				endCol:      availW,
				valStartCol: valStartCol,
				index:       i,
			})
			rows = append(rows, line)
		}
	}

	// Keep footer pinned cleanly at the bottom of the screen.
	targetBodyEnd := capacity - detailRows - len(extras) - footerRows
	for len(rows) < targetBodyEnd {
		rows = append(rows, "")
	}

	if detailRows > 0 {
		rows = append(rows, divider)
		descLine := ""
		if len(items) > 0 && selected >= 0 && selected < len(items) {
			descLine = MenuDisplayText(items[selected].Description)
		} else if !searching {
			descLine = MenuDisplayText(categories[activeCat].Description)
		}
		rows = append(rows, muted.Render("  "+style.TruncateCells(descLine, max(1, availW-2))))

		if noticeText != "" {
			nStyle := style.NewStyle().Foreground(theme.Success)
			if noticeIsError {
				nStyle = style.NewStyle().Foreground(theme.Error).Bold(true)
			}
			rows = append(rows, "  "+nStyle.Render(style.TruncateCells(MenuDisplayText(noticeText), max(1, availW-2))))
		} else if len(items) > 0 && selected >= 0 && selected < len(items) {
			it := items[selected]
			hint := "Enter edit"
			switch {
			case it.IsBool:
				hint = "Enter/Space/←→ or click toggle"
			case len(it.Options) > 0:
				hint = "←→/Space cycle · Enter/click pick from list"
			case it.OnAction != nil:
				hint = "Enter/click run action"
			}
			valText := ""
			if it.Value != nil {
				valText = MenuDisplayText(it.Value())
			}
			info := fmt.Sprintf("Value: %s  (%s)", valText, hint)
			if valText == "" {
				info = hint
			}
			rows = append(rows, "  "+muted.Render(style.TruncateCells(info, max(1, availW-2))))
		} else {
			rows = append(rows, "")
		}
	}

	rows = append(rows, extras...)

	footer := "  Tab/Shift+Tab category · ↑↓ move · ←→/Space cycle · Enter/click edit · Esc/Ctrl+S save · Ctrl+C cancel"
	if availW < 104 {
		footer = "  Tab cat · ↑↓ move · ←→ cycle · Enter/click · Esc/Ctrl+S save · Ctrl+C cancel"
	}
	if availW < 78 {
		footer = "  Tab cat · ↑↓ · Enter · Esc save · Ctrl+C cancel"
	}
	if availW < 50 {
		footer = "  Tab · ↑↓ · Esc save · ^C cancel"
	}
	rows = append(rows, muted.Render(style.TruncateCells(footer, availW)))

	return rows[:min(len(rows), capacity)], layout
}

func renderCategoryTabBar(categories []SettingCategory, activeCat int, searching bool, width, termRow int, theme style.UITheme) (string, []tabHit) {
	activeStyle := style.NewStyle().Foreground(theme.Primary).Bold(true)
	inactiveStyle := style.NewStyle().Foreground(theme.TextMuted)
	borderStyle := style.NewStyle().Foreground(theme.Border)

	// Measure each tab label.
	type tabToken struct {
		idx   int
		plain string
		w     int
	}
	tokens := make([]tabToken, len(categories))
	for i, cat := range categories {
		plain := " " + cat.Label + " "
		if i == activeCat && !searching {
			plain = "[" + cat.Label + "]"
		}
		tokens[i] = tabToken{idx: i, plain: plain, w: style.CellWidth(plain)}
	}

	// Fit as many tabs as possible, keeping activeCat visible.
	start, end := 0, len(tokens)
	totalWidth := func(s, e int) int {
		sum := 1 // leading space
		for i := s; i < e; i++ {
			sum += tokens[i].w
			if i+1 < e {
				sum += 1
			}
		}
		if s > 0 {
			sum += 2
		}
		if e < len(tokens) {
			sum += 2
		}
		return sum
	}
	if totalWidth(start, end) > width {
		start, end = activeCat, activeCat+1
		for {
			expanded := false
			if end < len(tokens) && totalWidth(start, end+1) <= width {
				end++
				expanded = true
			}
			if start > 0 && totalWidth(start-1, end) <= width {
				start--
				expanded = true
			}
			if !expanded {
				break
			}
		}
	}

	var sb strings.Builder
	sb.WriteByte(' ')
	col := 2 // 1-based next column after leading space
	if start > 0 {
		sb.WriteString(borderStyle.Render("‹ "))
		col += 2
	}
	hits := make([]tabHit, 0, end-start)
	for i := start; i < end; i++ {
		tok := tokens[i]
		if i > start {
			sb.WriteByte(' ')
			col++
		}
		if i == activeCat && !searching {
			sb.WriteString(activeStyle.Render(tok.plain))
		} else {
			sb.WriteString(inactiveStyle.Render(tok.plain))
		}
		hits = append(hits, tabHit{
			termRow:  termRow,
			startCol: col,
			endCol:   col + tok.w - 1,
			index:    tok.idx,
		})
		col += tok.w
	}
	if end < len(tokens) {
		sb.WriteString(borderStyle.Render(" ›"))
	}
	return sb.String(), hits
}

// settingLabelColumn sizes the left label column from the longest setting name
// in the current list so values sit neatly beside labels instead of stretching
// across wide terminals.
func settingLabelColumn(items []*SettingItem, showCategory bool, usable int) (labelCol, leaderGap int) {
	maxLabel := 0
	for _, it := range items {
		if it == nil {
			continue
		}
		w := style.CellWidth(MenuDisplayText(it.Name))
		if showCategory && it.Category != "" {
			w += style.CellWidth(" [" + it.Category + "]")
		}
		if w > maxLabel {
			maxLabel = w
		}
	}
	if maxLabel == 0 {
		return 0, 0
	}
	minVal := min(24, max(12, usable/3))
	leaderGap = 3
	maxAllowed := usable - minVal - leaderGap - 2
	if maxAllowed < 8 {
		leaderGap = 1
		maxAllowed = usable - minVal - leaderGap - 2
	}
	if maxAllowed < 8 {
		leaderGap = 0
		maxAllowed = max(6, usable-minVal-1)
	}
	labelCol = min(maxLabel, maxAllowed)
	return labelCol, leaderGap
}

func formatCategorizedSettingRow(item *SettingItem, selected, showCategory bool, width, labelCol, leaderGap int, theme style.UITheme) (string, int) {
	if item == nil {
		return "", width
	}
	marker := "  "
	nameStyle := style.NewStyle().Foreground(theme.Text)
	if selected {
		marker = style.NewStyle().Foreground(theme.Primary).Bold(true).Render("› ")
		nameStyle = style.NewStyle().Foreground(theme.Primary).Bold(true)
	}
	muted := style.NewStyle().Foreground(theme.TextMuted)
	leaderStyle := style.NewStyle().Foreground(theme.Border)

	label := MenuDisplayText(item.Name)
	catTag := ""
	catTagW := 0
	if showCategory && item.Category != "" {
		catTag = " [" + item.Category + "]"
		catTagW = style.CellWidth(catTag)
	}

	nameMax := max(4, labelCol-catTagW)
	if style.CellWidth(label) > nameMax {
		label = style.TruncateCells(label, nameMax)
	}
	labelW := style.CellWidth(label)
	usedLabel := labelW + catTagW

	sepCells := max(1, labelCol-usedLabel+1)
	leaderLen := 0
	if leaderGap > 0 {
		leaderLen = max(1, (labelCol-usedLabel)+leaderGap)
		sepCells = 1 + leaderLen + 1
	}

	// Prefix is 1 leading space + 2-cell marker = 3 cells.
	valOffset := 3 + usedLabel + sepCells
	valMax := min(max(4, width-valOffset), 60)
	valFormatted := FormatSettingValueControl(item, selected, valMax, theme)

	var sb strings.Builder
	sb.WriteByte(' ')
	sb.WriteString(marker)
	sb.WriteString(nameStyle.Render(label))
	if catTag != "" {
		sb.WriteString(muted.Render(catTag))
	}
	valStartCol := valOffset + 1 // 1-based terminal column
	if valFormatted != "" {
		if leaderLen > 0 {
			sb.WriteByte(' ')
			sb.WriteString(leaderStyle.Render(strings.Repeat("·", leaderLen)))
			sb.WriteByte(' ')
		} else {
			sb.WriteString(strings.Repeat(" ", sepCells))
		}
		sb.WriteString(valFormatted)
	}
	return sb.String(), valStartCol
}
