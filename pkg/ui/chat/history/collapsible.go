package history

import (
	"errors"
	"fmt"
	"maps"
	"strings"

	"github.com/gni/loop/pkg/ui"
	"github.com/gni/loop/pkg/ui/render"
	"github.com/gni/loop/pkg/ui/render/scrollback"
	"github.com/gni/loop/pkg/ui/style"
	"slices"
)

// collapsibleRecorder captures 0-based row spans for every individually
// collapsible element as PrintSessionHistory streams into a Scrollback page.
type collapsibleRecorder struct {
	rows            *scrollback.Scrollback
	pendingNewlines func() int
	spans           []render.CollapsibleSpan
	active          map[string]int
}

func newCollapsibleRecorder(rows *scrollback.Scrollback, pendingNewlines func() int) *collapsibleRecorder {
	return &collapsibleRecorder{
		rows:            rows,
		pendingNewlines: pendingNewlines,
		active:          make(map[string]int),
	}
}

func (r *collapsibleRecorder) currentRow(isEnd bool) int {
	if r == nil || r.rows == nil {
		return 0
	}
	pending := 0
	if r.pendingNewlines != nil {
		pending = r.pendingNewlines()
	}
	row := r.rows.CurrentRow() + pending
	if isEnd && pending == 0 && r.rows.CurrentCol() > 0 {
		row++
	}
	return row
}

func (r *collapsibleRecorder) onSection(id string, collapsed bool, phase render.CollapsiblePhase) {
	if r == nil || id == "" {
		return
	}
	switch phase {
	case render.CollapsibleStart:
		start := r.currentRow(false)
		r.active[id] = len(r.spans)
		r.spans = append(r.spans, render.CollapsibleSpan{
			ID:        id,
			StartRow:  start,
			HeaderEnd: start,
			EndRow:    start,
			Collapsed: collapsed,
		})
	case render.CollapsibleHeaderEnd:
		if idx, ok := r.active[id]; ok {
			r.spans[idx].HeaderEnd = r.currentRow(true)
		}
	case render.CollapsibleFooterStart:
		if idx, ok := r.active[id]; ok {
			r.spans[idx].FooterStart = r.currentRow(false)
		}
	case render.CollapsibleEnd:
		if idx, ok := r.active[id]; ok {
			end := r.currentRow(true)
			if end <= r.spans[idx].StartRow {
				end = r.spans[idx].StartRow + 1
			}
			r.spans[idx].EndRow = end
			if r.spans[idx].HeaderEnd <= r.spans[idx].StartRow {
				r.spans[idx].HeaderEnd = min(r.spans[idx].StartRow+1, end)
			}
			delete(r.active, id)
		}
	}
}

func (r *collapsibleRecorder) finish(totalRows int) []render.CollapsibleSpan {
	if r == nil || len(r.spans) == 0 || totalRows <= 0 {
		return nil
	}
	out := make([]render.CollapsibleSpan, 0, len(r.spans))
	for _, sp := range r.spans {
		if sp.StartRow < 0 {
			sp.StartRow = 0
		}
		if sp.StartRow >= totalRows {
			continue
		}
		if sp.EndRow <= sp.StartRow {
			sp.EndRow = sp.StartRow + 1
		}
		if sp.EndRow > totalRows {
			sp.EndRow = totalRows
		}
		if sp.HeaderEnd <= sp.StartRow {
			sp.HeaderEnd = min(sp.StartRow+1, sp.EndRow)
		}
		if sp.HeaderEnd > sp.EndRow {
			sp.HeaderEnd = sp.EndRow
		}
		if sp.FooterStart < sp.StartRow || sp.FooterStart >= sp.EndRow {
			sp.FooterStart = 0
		}
		out = append(out, sp)
	}
	return out
}

// syncGlobalCollapseChangeLocked clears per-element overrides whenever the
// global CollapseResults toggle changes (Ctrl+O, navbar badge, /toggle, /config)
// so a global expand/collapse applies uniformly across the transcript.
func (h *ChatHistory) syncGlobalCollapseChangeLocked() {
	if h == nil || h.a == nil {
		return
	}
	globalCollapse := h.a.LiveSettings().CollapseResults
	if globalCollapse == h.lastCollapseResults {
		return
	}
	h.lastCollapseResults = globalCollapse
	for _, turn := range h.turns {
		if len(turn.collapseOverrides) > 0 {
			turn.collapseOverrides = nil
			turn.appearance = appearanceKey{}
			turn.failedLayout = appearanceKey{}
		}
	}
}

func (h *ChatHistory) turnAppearanceKey(turn *displayTurn) appearanceKey {
	return turnAppearanceKeyWithBase(h.appearanceKey(), turn)
}

func turnAppearanceKeyWithBase(base appearanceKey, turn *displayTurn) appearanceKey {
	if turn == nil || len(turn.collapseOverrides) == 0 {
		return base
	}
	keys := make([]string, 0, len(turn.collapseOverrides))
	for id := range turn.collapseOverrides {
		keys = append(keys, id)
	}
	slices.Sort(keys)
	var b strings.Builder
	for i, id := range keys {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(id)
		if turn.collapseOverrides[id] {
			b.WriteString("=1")
		} else {
			b.WriteString("=0")
		}
	}
	base.overrides = b.String()
	return base
}

func spanHitForRow(span render.CollapsibleSpan, relRow int, globalCollapse bool, isHover bool) bool {
	if relRow < span.StartRow || relRow >= span.EndRow {
		return false
	}
	if span.Collapsed {
		return true
	}
	headerEnd := max(span.HeaderEnd, span.StartRow+1)
	inHeader := relRow >= span.StartRow && relRow < headerEnd
	inFooter := span.FooterStart > 0 && relRow >= span.FooterStart && relRow < span.EndRow
	if inHeader || inFooter {
		return true
	}
	// When global mode is collapsed and this specific block was expanded,
	// clicking anywhere inside the block collapses it back without forcing
	// the user to hunt for the header row.
	if !isHover && globalCollapse {
		return true
	}
	return false
}

func rowLooksCollapsible(plain string) bool {
	trimmed := strings.TrimSpace(plain)
	if trimmed == "" {
		return false
	}
	return strings.Contains(trimmed, "lines hidden") ||
		strings.Contains(trimmed, "line hidden") ||
		strings.Contains(trimmed, "options hidden") ||
		strings.Contains(trimmed, "option hidden") ||
		strings.Contains(trimmed, "details hidden") ||
		strings.Contains(trimmed, "full result hidden") ||
		strings.Contains(trimmed, "Ctrl+O to expand") ||
		strings.Contains(trimmed, "Ctrl+O to inspect")
}

// isHoverOverCollapsible reports whether terminal cell (x, y) sits over a
// clickable collapsible block without performing any disk I/O or layout work.
func (h *ChatHistory) isHoverOverCollapsible(x, y int) bool {
	return h.hoveredCollapsibleRow(x, y) >= 0
}

// hoveredCollapsibleRow returns the 0-based document row of the clickable
// collapsible element under 1-based terminal cell (x, y), or -1 if none.
func (h *ChatHistory) hoveredCollapsibleRow(x, y int) int {
	if h == nil || h.closed.Load() || h.isNativeScroll() || h.a == nil || y < 1 {
		return -1
	}
	ui.TerminalMu.Lock()
	defer ui.TerminalMu.Unlock()
	if h.buffer == nil || y > h.buffer.Height {
		return -1
	}
	if y == 1 && h.stickyQuestionVisibleLocked() {
		return -1
	}
	docRow := h.currentViewTopLocked() + (y - 1)
	globalCollapse := h.a.LiveSettings().CollapseResults
	activeTurn := h.reader != nil && h.reader.ActiveTurn.Load()
	for _, turn := range h.turns {
		if docRow < turn.start || docRow >= turn.end {
			continue
		}
		if turn.fragment != nil || (len(turn.messages) == 0 && turn.size == 0) {
			return -1
		}
		if turn == h.active && activeTurn {
			return -1
		}
		if turn.collapsiblesSynced && turn.collapsiblesWidth == h.buffer.Width {
			relRow := docRow - turn.start
			for _, sp := range turn.collapsibles {
				if spanHitForRow(sp, relRow, globalCollapse, true) {
					return docRow
				}
			}
			return -1
		}
		if rowLooksCollapsible(h.buffer.RowPlainText(docRow)) {
			return docRow
		}
		return -1
	}
	return -1
}

func (h *ChatHistory) renderTurnPageLocked(turn *displayTurn, overrides map[string]bool) (*scrollback.Scrollback, []render.CollapsibleSpan, error) {
	messages, err := h.turnMessages(turn)
	if err != nil {
		return nil, nil, fmt.Errorf("load display turn: %w", err)
	}
	if len(messages) == 0 {
		return nil, nil, nil
	}
	cfgSnapshot, cfgErr := h.a.Configuration()
	if cfgErr != nil {
		return nil, nil, fmt.Errorf("read configuration: %w", cfgErr)
	}
	live := h.a.LiveSettings()
	theme := style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)

	rows := h.buffer.NewHistoryPage()
	out := &turnReplayWriter{historyPageWriter: historyPageWriter{rows: rows}}
	rec := newCollapsibleRecorder(rows, func() int { return out.newlines })
	ui.PrintSessionHistoryWithOptions(out, messages, theme, cfgSnapshot, nil, nil, overrides, rec.onSection)
	if err := errors.Join(rows.Err(), out.err); err != nil {
		_ = rows.Close()
		return nil, nil, fmt.Errorf("rebuild display turn: %w", err)
	}
	spans := rec.finish(rows.HistoryRowCount())
	return rows, spans, nil
}

func findSpanInTurn(
	spans []render.CollapsibleSpan,
	relRow int,
	globalCollapse bool,
	clickedPlain string,
	refRows *scrollback.Scrollback,
	allowFuzzy bool,
) (render.CollapsibleSpan, bool) {
	if allowFuzzy && refRows != nil {
		trimmedClicked := strings.TrimSpace(clickedPlain)
		if trimmedClicked != "" {
			// For freshly live-streamed turns whose spacing may differ slightly
			// from PrintSessionHistory, prefer a nearby row whose text matches.
			for _, delta := range []int{0, -1, 1, -2, 2} {
				cand := relRow + delta
				if cand < 0 || cand >= refRows.HistoryRowCount() {
					continue
				}
				if strings.TrimSpace(refRows.RowPlainText(cand)) != trimmedClicked {
					continue
				}
				for _, sp := range spans {
					if spanHitForRow(sp, cand, globalCollapse, false) {
						return sp, true
					}
				}
			}
		}
	}
	for _, sp := range spans {
		if spanHitForRow(sp, relRow, globalCollapse, false) {
			return sp, true
		}
	}
	return render.CollapsibleSpan{}, false
}

// handleCollapsibleClickLocked expands or collapses only the specific element
// clicked at 1-based viewport coordinates (x, y). Caller holds ui.TerminalMu.
func (h *ChatHistory) handleCollapsibleClickLocked(x, y int) bool {
	if h == nil || h.closed.Load() || h.isNativeScroll() || h.buffer == nil || h.a == nil {
		return false
	}
	if y < 1 || y > h.buffer.Height {
		return false
	}
	if y == 1 && h.stickyQuestionVisibleLocked() {
		return false
	}
	h.syncGlobalCollapseChangeLocked()
	h.hoverCollapsibleRowPlus1 = 0
	docRow := h.currentViewTopLocked() + (y - 1)
	activeTurn := h.reader != nil && h.reader.ActiveTurn.Load()

	turnIdx := -1
	for i, turn := range h.turns {
		if docRow >= turn.start && docRow < turn.end {
			turnIdx = i
			break
		}
	}
	if turnIdx < 0 {
		return false
	}
	turn := h.turns[turnIdx]
	if turn.fragment != nil || (len(turn.messages) == 0 && turn.size == 0) {
		return false
	}
	if turn == h.active && activeTurn {
		return false
	}

	globalCollapse := h.a.LiveSettings().CollapseResults
	relRow := docRow - turn.start
	clickedPlain := h.buffer.RowPlainText(docRow)

	var refRows *scrollback.Scrollback
	if !turn.collapsiblesSynced || turn.collapsiblesWidth != h.buffer.Width {
		builtRows, builtSpans, err := h.renderTurnPageLocked(turn, turn.collapseOverrides)
		if err != nil {
			h.historyErr = err
			return false
		}
		if builtRows == nil {
			return false
		}
		refRows = builtRows
		defer refRows.Close()
		turn.collapsibles = builtSpans
		turn.collapsiblesWidth = h.buffer.Width
		turn.collapsiblesSynced = true
	}

	hit, ok := findSpanInTurn(turn.collapsibles, relRow, globalCollapse, clickedPlain, refRows, turn.liveStreamed)
	if !ok {
		return false
	}

	nextCollapsed := !hit.Collapsed
	nextOverrides := maps.Clone(turn.collapseOverrides)
	if nextCollapsed == globalCollapse {
		delete(nextOverrides, hit.ID)
		if len(nextOverrides) == 0 {
			nextOverrides = nil
		}
	} else {
		if nextOverrides == nil {
			nextOverrides = make(map[string]bool, 1)
		}
		nextOverrides[hit.ID] = nextCollapsed
	}

	prevViewTop := h.currentViewTopLocked()
	oldHeaderDocRow := turn.start + hit.StartRow
	headerScreenOffset := oldHeaderDocRow - prevViewTop
	if headerScreenOffset < 0 || headerScreenOffset >= h.buffer.Height {
		headerScreenOffset = max(0, min(y-1, h.buffer.Height-1))
	}

	oldOverrides := turn.collapseOverrides
	turn.collapseOverrides = nextOverrides
	targetKey := h.turnAppearanceKey(turn)

	var (
		newRows  *scrollback.Scrollback
		newSpans []render.CollapsibleSpan
	)
	if cached := turn.alternate; cached != nil && cached.key == targetKey && cached.rows.Width == h.buffer.Width && cached.collapsiblesSynced {
		newRows = cached.rows
		newSpans = append([]render.CollapsibleSpan(nil), cached.collapsibles...)
	} else {
		var err error
		newRows, newSpans, err = h.renderTurnPageLocked(turn, nextOverrides)
		if err != nil || newRows == nil {
			turn.collapseOverrides = oldOverrides
			if err != nil {
				h.historyErr = err
			}
			return false
		}
	}

	h.swapTurnRowsLocked(turnIdx, newRows, targetKey, newSpans, true, true, true)

	newHeaderDocRow := turn.start + hit.StartRow
	for _, sp := range newSpans {
		if sp.ID == hit.ID {
			newHeaderDocRow = turn.start + sp.StartRow
			break
		}
	}

	if h.browsing {
		desiredTop := newHeaderDocRow - headerScreenOffset
		h.top = min(h.buffer.Base(), max(0, desiredTop))
		h.browsing = h.top < h.buffer.Base()
	} else if newHeaderDocRow < h.buffer.Base() {
		// Expanding a tall block while at the bottom would scroll its header off
		// the top of the viewport; anchor the view so the clicked element stays
		// right under the user's cursor.
		desiredTop := newHeaderDocRow - max(0, min(headerScreenOffset, max(0, h.buffer.Height-2)))
		h.top = min(h.buffer.Base(), max(0, desiredTop))
		h.browsing = h.top < h.buffer.Base()
	} else {
		h.top = h.buffer.Base()
		h.browsing = false
	}

	if h.active == nil && turn.end > h.buffer.Base() {
		h.syncHistoryWriterLocked()
	}
	h.paintLocked()
	return true
}
