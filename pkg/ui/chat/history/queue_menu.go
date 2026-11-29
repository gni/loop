package history

import (
	"loop/pkg/ui"
	"loop/pkg/ui/render"
	"loop/pkg/ui/style"
)

const queueMenuMaxVisible = 10

func (h *ChatHistory) setQueueMenuOpenLocked(open bool) {
	h.queueMenuOpen = open
	h.queueMenuOpenAtomic.Store(open)
	if !open {
		h.queueHover = render.QueueMenuHover{}
		h.queueMenuHeaderRow = 0
		h.queueMenuStartRow = 0
		h.queueMenuEndRow = 0
		h.queueMenuLayout = render.QueueMenuLayout{}
		h.setHoverPointer(false)
	}
}

// QueueMenuActive reports whether the inline half-height queue panel is open.
func (h *ChatHistory) QueueMenuActive() bool {
	if h == nil || h.closed.Load() {
		return false
	}
	return h.queueMenuOpenAtomic.Load()
}

// OpenQueueMenu opens the inline queue panel above the prompt when at least one
// prompt is queued. Returns true if the panel is open after the call.
func (h *ChatHistory) OpenQueueMenu() bool {
	if h == nil || h.closed.Load() || h.reader == nil || h.isNativeScroll() {
		return false
	}
	if h.reader.QueueLen() == 0 {
		return false
	}
	ui.TerminalMu.Lock()
	defer ui.TerminalMu.Unlock()
	if h.captureOnly {
		return false
	}
	if h.slashMenuOpen {
		h.slashForced = false
		h.slashDismissedQuery = ""
		h.slashItems = nil
		h.slashQuery = ""
		h.slashTitle = ""
		h.setSlashMenuOpenLocked(false)
	}
	if h.browsing {
		h.top = h.buffer.Base()
		h.browsing = false
		h.pendingUp = 0
		h.pendingHome = false
		h.layoutScroll = 0
	}
	h.queueSelected = 0
	h.queueScroll = 0
	h.queueHover = render.QueueMenuHover{}
	h.setQueueMenuOpenLocked(true)
	h.paintLocked()
	return true
}

// ToggleQueueMenu opens the inline queue panel if closed (and non-empty), or
// closes it if already open.
func (h *ChatHistory) ToggleQueueMenu() bool {
	if h == nil || h.closed.Load() || h.reader == nil || h.isNativeScroll() {
		return false
	}
	if h.queueMenuOpenAtomic.Load() {
		h.CloseQueueMenu()
		return true
	}
	return h.OpenQueueMenu()
}

// CloseQueueMenu dismisses the inline queue panel and restores the viewport rows beneath it.
func (h *ChatHistory) CloseQueueMenu() {
	if h == nil || h.closed.Load() {
		return
	}
	ui.TerminalMu.Lock()
	defer ui.TerminalMu.Unlock()
	wasOpen := h.queueMenuOpen
	h.setQueueMenuOpenLocked(false)
	if wasOpen && !h.captureOnly {
		h.paintLocked()
	}
}

// RefreshQueueMenu syncs an open queue panel after queue membership changes
// (for example when a background turn dequeues a prompt or a new one is added).
func (h *ChatHistory) RefreshQueueMenu() {
	if h == nil || h.closed.Load() || !h.queueMenuOpenAtomic.Load() {
		return
	}
	ui.TerminalMu.Lock()
	defer ui.TerminalMu.Unlock()
	if !h.queueMenuOpen {
		return
	}
	if h.reader == nil || h.reader.QueueLen() == 0 {
		h.setQueueMenuOpenLocked(false)
	}
	if !h.captureOnly {
		h.paintLocked()
	}
}

func (h *ChatHistory) shouldRenderQueueMenuLocked() bool {
	return h.queueMenuOpen && !h.browsing && !h.searchEditing && !h.captureOnly && h.reader != nil && h.reader.QueueLen() > 0
}

func (h *ChatHistory) snapshotQueueItems() []render.QueueMenuItem {
	if h.reader == nil {
		return nil
	}
	raw := h.reader.GetQueuedPrompts()
	if len(raw) == 0 {
		return nil
	}
	items := make([]render.QueueMenuItem, len(raw))
	for i, p := range raw {
		items[i] = render.QueueMenuItem{ID: p.ID, Text: p.Text}
	}
	return items
}

func (h *ChatHistory) decorateQueueMenuLocked(rows []string) []string {
	if !h.shouldRenderQueueMenuLocked() || len(rows) < 2 || h.buffer == nil {
		h.queueMenuHeaderRow = 0
		h.queueMenuStartRow = 0
		h.queueMenuEndRow = 0
		h.queueMenuLayout = render.QueueMenuLayout{}
		return rows
	}
	items := h.snapshotQueueItems()
	if len(items) == 0 {
		h.setQueueMenuOpenLocked(false)
		return rows
	}
	if h.queueSelected >= len(items) {
		h.queueSelected = len(items) - 1
	}
	if h.queueSelected < 0 {
		h.queueSelected = 0
	}

	// Cap the panel to at most half the chat viewport height (minus 1 for the header).
	halfBudget := max(1, len(rows)/2-1)
	maxVisible := min(queueMenuMaxVisible, min(halfBudget, max(1, len(rows)-1)))

	live := h.a.LiveSettings()
	theme := style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)
	layout := render.RenderQueueMenuRows(
		items, h.queueSelected, h.queueScroll, h.buffer.Width, maxVisible, h.queueHover, theme,
	)
	if len(layout.Rows) == 0 || layout.VisibleCount == 0 {
		h.queueMenuHeaderRow = 0
		h.queueMenuStartRow = 0
		h.queueMenuEndRow = 0
		h.queueMenuLayout = render.QueueMenuLayout{}
		return rows
	}
	h.queueScroll = layout.VisibleStart
	h.queueMenuLayout = layout

	out := append([]string(nil), rows...)
	startIdx := len(out) - len(layout.Rows)
	for i, line := range layout.Rows {
		out[startIdx+i] = line
	}
	// Terminal rows are 1-based; row 0 of layout.Rows is the header line, rows 1..VisibleCount are items.
	h.queueMenuHeaderRow = startIdx + 1
	h.queueMenuStartRow = startIdx + 2
	h.queueMenuEndRow = startIdx + len(layout.Rows)
	return out
}

func (h *ChatHistory) queueMenuHintLocked(width int, theme style.UITheme) string {
	if !h.shouldRenderQueueMenuLocked() {
		return ""
	}
	text := "↑↓ scroll · click [×] or Del remove · click [clear all] · Esc close"
	return style.NewStyle().Foreground(theme.TextMuted).Render(style.TruncateCells(text, max(1, width-1)))
}

func (h *ChatHistory) hitTestQueueMenuLocked(x, y int) (inside bool, hover render.QueueMenuHover) {
	if !h.shouldRenderQueueMenuLocked() || h.queueMenuHeaderRow <= 0 {
		return false, render.QueueMenuHover{}
	}
	if y < h.queueMenuHeaderRow || y > h.queueMenuEndRow {
		return false, render.QueueMenuHover{}
	}
	if y == h.queueMenuHeaderRow {
		if h.queueMenuLayout.CloseStartCol > 0 && x >= h.queueMenuLayout.CloseStartCol && x <= h.queueMenuLayout.CloseEndCol {
			return true, render.QueueMenuHover{Kind: render.QueueMenuHoverClose}
		}
		if h.queueMenuLayout.ClearStartCol > 0 && x >= h.queueMenuLayout.ClearStartCol && x <= h.queueMenuLayout.ClearEndCol {
			return true, render.QueueMenuHover{Kind: render.QueueMenuHoverClear}
		}
		return true, render.QueueMenuHover{}
	}
	rowOffset := y - h.queueMenuHeaderRow
	for _, hit := range h.queueMenuLayout.RowHits {
		if hit.RowOffset != rowOffset {
			continue
		}
		if x >= hit.DelStartCol-1 && x <= hit.DelEndCol+1 {
			return true, render.QueueMenuHover{Kind: render.QueueMenuHoverDelete, Index: hit.Index}
		}
		return true, render.QueueMenuHover{Kind: render.QueueMenuHoverRow, Index: hit.Index}
	}
	return true, render.QueueMenuHover{}
}

func (h *ChatHistory) handleQueueMenuHover(x, y int) (inside, clickable bool) {
	if !h.queueMenuOpenAtomic.Load() {
		return false, false
	}
	ui.TerminalMu.Lock()
	defer ui.TerminalMu.Unlock()
	inside, next := h.hitTestQueueMenuLocked(x, y)
	if !inside {
		if h.queueHover.Kind != render.QueueMenuHoverNone {
			h.queueHover = render.QueueMenuHover{}
			h.paintLocked()
		}
		return false, false
	}
	if next != h.queueHover {
		h.queueHover = next
		h.paintLocked()
	}
	return true, next.Kind != render.QueueMenuHoverNone
}

func (h *ChatHistory) handleQueueMenuClick(x, y int) bool {
	if !h.queueMenuOpenAtomic.Load() {
		return false
	}
	notifyChanged := false
	handled := false

	ui.TerminalMu.Lock()
	if h.shouldRenderQueueMenuLocked() && h.queueMenuHeaderRow > 0 {
		inside, target := h.hitTestQueueMenuLocked(x, y)
		handled = true
		if !inside {
			h.setQueueMenuOpenLocked(false)
			h.paintLocked()
		} else {
			switch target.Kind {
			case render.QueueMenuHoverClose:
				h.setQueueMenuOpenLocked(false)
				h.paintLocked()
			case render.QueueMenuHoverClear:
				if h.reader != nil && h.reader.ClearQueue() > 0 {
					notifyChanged = true
				}
				h.setQueueMenuOpenLocked(false)
				h.paintLocked()
			case render.QueueMenuHoverDelete:
				rowOffset := y - h.queueMenuHeaderRow
				for _, hit := range h.queueMenuLayout.RowHits {
					if hit.RowOffset == rowOffset {
						if h.reader != nil && h.reader.RemoveQueuedPromptByID(hit.ItemID) {
							notifyChanged = true
						}
						break
					}
				}
				if h.reader == nil || h.reader.QueueLen() == 0 {
					h.setQueueMenuOpenLocked(false)
				}
				h.paintLocked()
			case render.QueueMenuHoverRow:
				if target.Index != h.queueSelected {
					h.queueSelected = target.Index
					h.paintLocked()
				}
			}
		}
	}
	ui.TerminalMu.Unlock()

	if notifyChanged && h.reader != nil {
		h.reader.NotifyQueueChanged()
	}
	return handled
}

func (h *ChatHistory) handleQueueMenuWheel(delta, x, y int) bool {
	if !h.queueMenuOpenAtomic.Load() || delta == 0 {
		return false
	}
	ui.TerminalMu.Lock()
	defer ui.TerminalMu.Unlock()
	if !h.shouldRenderQueueMenuLocked() || h.queueMenuHeaderRow <= 0 {
		return false
	}
	if y < h.queueMenuHeaderRow || y > h.queueMenuEndRow {
		return false
	}
	total := h.reader.QueueLen()
	if total == 0 {
		return true
	}
	visCount := max(1, h.queueMenuEndRow-h.queueMenuStartRow+1)
	maxStart := max(0, total-visCount)
	nextScroll := min(maxStart, max(0, h.queueScroll+delta))
	nextSel := min(total-1, max(0, h.queueSelected+delta))
	if nextSel < nextScroll {
		nextSel = nextScroll
	}
	if nextSel >= nextScroll+visCount {
		nextSel = nextScroll + visCount - 1
	}
	if nextScroll != h.queueScroll || nextSel != h.queueSelected {
		h.queueScroll = nextScroll
		h.queueSelected = nextSel
		h.paintLocked()
	}
	return true
}

func (h *ChatHistory) handleQueueMenuKey(action string) bool {
	if !h.queueMenuOpenAtomic.Load() {
		return false
	}
	notifyChanged := false
	handled := false

	ui.TerminalMu.Lock()
	if h.shouldRenderQueueMenuLocked() {
		switch action {
		case "\x1b":
			h.setQueueMenuOpenLocked(false)
			h.paintLocked()
			handled = true
		case "\x1b[A", "\x1bOA":
			total := h.reader.QueueLen()
			if total > 0 {
				h.queueSelected = (h.queueSelected - 1 + total) % total
				h.paintLocked()
			}
			handled = true
		case "\x1b[B", "\x1bOB":
			total := h.reader.QueueLen()
			if total > 0 {
				h.queueSelected = (h.queueSelected + 1) % total
				h.paintLocked()
			}
			handled = true
		case "\x1b[3~":
			items := h.snapshotQueueItems()
			if len(items) > 0 {
				idx := min(max(0, h.queueSelected), len(items)-1)
				if h.reader.RemoveQueuedPromptByID(items[idx].ID) {
					notifyChanged = true
				}
				if h.reader.QueueLen() == 0 {
					h.setQueueMenuOpenLocked(false)
				}
				h.paintLocked()
			}
			handled = true
		}
	}
	ui.TerminalMu.Unlock()

	if notifyChanged && h.reader != nil {
		h.reader.NotifyQueueChanged()
	}
	return handled
}
