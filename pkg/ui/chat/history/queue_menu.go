package history

import (
	"fmt"
	"strings"
	"time"

	"loop/pkg/agent"
	"loop/pkg/agent/tool"
	"loop/pkg/ui"
	"loop/pkg/ui/render"
	"loop/pkg/ui/style"
)

const queueMenuMaxVisible = 10

type inlinePanelMode uint8

const (
	panelModeQueue inlinePanelMode = iota
	panelModeTodo
	panelModeTasks
)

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

// QueueMenuActive reports whether the shared inline half-height panel (queue, todo, or tasks) is open.
func (h *ChatHistory) QueueMenuActive() bool {
	if h == nil || h.closed.Load() {
		return false
	}
	return h.queueMenuOpenAtomic.Load()
}

func initialTodoSelection(todos []tool.TodoItem) int {
	for i, item := range todos {
		switch strings.ToLower(strings.TrimSpace(item.Status)) {
		case "in_progress", "running":
			return i
		}
	}
	return 0
}

func initialTasksSelection(tasks []agent.TaskInfo) int {
	for i, item := range tasks {
		if strings.EqualFold(strings.TrimSpace(item.Status), "running") {
			return i
		}
	}
	return 0
}

func (h *ChatHistory) panelItemCount(mode inlinePanelMode) int {
	switch mode {
	case panelModeTodo:
		if h.a == nil {
			return 0
		}
		return len(h.a.GetTodos())
	case panelModeTasks:
		if h.a == nil {
			return 0
		}
		return len(h.a.ListTasks())
	default:
		if h.reader == nil {
			return 0
		}
		return h.reader.QueueLen()
	}
}

func (h *ChatHistory) openInlinePanel(mode inlinePanelMode) bool {
	if h == nil || h.closed.Load() || h.isNativeScroll() {
		return false
	}
	if h.panelItemCount(mode) == 0 {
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
	h.queuePanelMode = mode
	h.queueSelected = 0
	if mode == panelModeTodo && h.a != nil {
		h.queueSelected = initialTodoSelection(h.a.GetTodos())
	} else if mode == panelModeTasks && h.a != nil {
		h.queueSelected = initialTasksSelection(h.a.ListTasks())
	}
	h.queueScroll = 0
	h.queueHover = render.QueueMenuHover{}
	h.setQueueMenuOpenLocked(true)
	h.paintLocked()
	return true
}

func (h *ChatHistory) toggleInlinePanel(mode inlinePanelMode) bool {
	if h == nil || h.closed.Load() || h.isNativeScroll() {
		return false
	}
	if h.queueMenuOpenAtomic.Load() {
		ui.TerminalMu.Lock()
		sameMode := h.queueMenuOpen && h.queuePanelMode == mode
		if sameMode {
			h.setQueueMenuOpenLocked(false)
			if !h.captureOnly {
				h.paintLocked()
			}
			ui.TerminalMu.Unlock()
			return true
		}
		ui.TerminalMu.Unlock()
	}
	return h.openInlinePanel(mode)
}

func (h *ChatHistory) refreshInlinePanel(mode inlinePanelMode) {
	if h == nil || h.closed.Load() || !h.queueMenuOpenAtomic.Load() {
		return
	}
	ui.TerminalMu.Lock()
	defer ui.TerminalMu.Unlock()
	if !h.queueMenuOpen || h.queuePanelMode != mode {
		return
	}
	if h.panelItemCount(mode) == 0 {
		h.setQueueMenuOpenLocked(false)
	}
	if !h.captureOnly {
		h.paintLocked()
	}
}

// OpenQueueMenu opens the inline queue panel above the prompt when at least one
// prompt is queued. Returns true if the panel is open after the call.
func (h *ChatHistory) OpenQueueMenu() bool {
	return h.openInlinePanel(panelModeQueue)
}

// ToggleQueueMenu opens the inline queue panel if closed (or switches to it
// from another panel mode), or closes it if already open.
func (h *ChatHistory) ToggleQueueMenu() bool {
	return h.toggleInlinePanel(panelModeQueue)
}

// OpenTodoMenu opens the shared inline panel in todo/plan mode when the agent
// has an active todo list. Returns true if the panel is open after the call.
func (h *ChatHistory) OpenTodoMenu() bool {
	return h.openInlinePanel(panelModeTodo)
}

// ToggleTodoMenu opens the shared inline panel in todo/plan mode if closed
// (or switches to it from another panel mode), or closes it if already open.
func (h *ChatHistory) ToggleTodoMenu() bool {
	return h.toggleInlinePanel(panelModeTodo)
}

// OpenTasksMenu opens the shared inline panel in background tasks mode when at
// least one tracked task exists. Returns true if the panel is open after the call.
func (h *ChatHistory) OpenTasksMenu() bool {
	return h.openInlinePanel(panelModeTasks)
}

// ToggleTasksMenu opens the shared inline panel in tasks mode if closed
// (or switches to it from another panel mode), or closes it if already open.
func (h *ChatHistory) ToggleTasksMenu() bool {
	return h.toggleInlinePanel(panelModeTasks)
}

// CloseQueueMenu dismisses the active inline panel and restores the viewport rows beneath it.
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
	h.refreshInlinePanel(panelModeQueue)
}

// RefreshTodoMenu syncs an open todo panel after the agent updates its plan.
func (h *ChatHistory) RefreshTodoMenu() {
	h.refreshInlinePanel(panelModeTodo)
}

// RefreshTasksMenu syncs an open background tasks panel after task state changes.
func (h *ChatHistory) RefreshTasksMenu() {
	h.refreshInlinePanel(panelModeTasks)
}

func (h *ChatHistory) stopOrRemoveTask(id string) {
	if h == nil || h.a == nil || id == "" {
		return
	}
	if err := h.a.KillTask(id); err != nil {
		_ = h.a.RemoveTask(id)
	}
}

func (h *ChatHistory) shouldRenderQueueMenuLocked() bool {
	return h.queueMenuOpen && !h.browsing && !h.searchEditing && !h.captureOnly && h.panelItemCount(h.queuePanelMode) > 0
}

func (h *ChatHistory) snapshotPanelItems(mode inlinePanelMode) ([]render.QueueMenuItem, render.InlinePanelOptions) {
	switch mode {
	case panelModeTodo:
		if h.a == nil {
			return nil, render.InlinePanelOptions{}
		}
		todos := h.a.GetTodos()
		if len(todos) == 0 {
			return nil, render.InlinePanelOptions{}
		}
		items := make([]render.QueueMenuItem, len(todos))
		completed := 0
		for i, t := range todos {
			status := strings.TrimSpace(t.Status)
			if status == "" {
				status = "pending"
			}
			if strings.EqualFold(status, "completed") {
				completed++
			}
			text := strings.TrimSpace(t.Task)
			if text == "" {
				text = strings.TrimSpace(t.ID)
			}
			items[i] = render.QueueMenuItem{
				ID:     uint64(i + 1),
				Text:   text,
				Status: status,
			}
		}
		return items, render.InlinePanelOptions{
			Title:       "todo",
			Counter:     fmt.Sprintf("%d/%d", completed, len(todos)),
			AllowClear:  false,
			AllowDelete: false,
		}
	case panelModeTasks:
		if h.a == nil {
			return nil, render.InlinePanelOptions{}
		}
		tasks := h.a.ListTasks()
		if len(tasks) == 0 {
			return nil, render.InlinePanelOptions{}
		}
		items := make([]render.QueueMenuItem, len(tasks))
		running := 0
		cmdMax := 64
		if h.buffer != nil && h.buffer.Width > 0 {
			cmdMax = max(16, h.buffer.Width-22)
		}
		for i, t := range tasks {
			status := strings.TrimSpace(t.Status)
			if status == "" {
				status = "running"
			}
			if strings.EqualFold(status, "running") {
				running++
			}
			cmd := strings.Join(strings.Fields(t.Command), " ")
			if cmd == "" {
				cmd = t.ID
			}
			if style.CellWidth(cmd) > cmdMax {
				cmd = style.TruncateCells(cmd, max(1, cmdMax-1)) + "…"
			}
			dur := t.Duration.Round(time.Second)
			items[i] = render.QueueMenuItem{
				ID:     uint64(i + 1),
				Key:    t.ID,
				Text:   fmt.Sprintf("%s · %s", cmd, dur),
				Status: status,
			}
		}
		counter := fmt.Sprintf("%d running", running)
		if running != len(tasks) {
			counter = fmt.Sprintf("%d/%d running", running, len(tasks))
		}
		return items, render.InlinePanelOptions{
			Title:       "tasks",
			Counter:     counter,
			AllowClear:  true,
			AllowDelete: true,
		}
	default:
		if h.reader == nil {
			return nil, render.InlinePanelOptions{}
		}
		raw := h.reader.GetQueuedPrompts()
		if len(raw) == 0 {
			return nil, render.InlinePanelOptions{}
		}
		items := make([]render.QueueMenuItem, len(raw))
		for i, p := range raw {
			items[i] = render.QueueMenuItem{ID: p.ID, Text: p.Text}
		}
		return items, render.InlinePanelOptions{
			Title:       "queue",
			AllowClear:  true,
			AllowDelete: true,
		}
	}
}

func (h *ChatHistory) decorateQueueMenuLocked(rows []string) []string {
	if !h.shouldRenderQueueMenuLocked() || len(rows) < 2 || h.buffer == nil {
		h.queueMenuHeaderRow = 0
		h.queueMenuStartRow = 0
		h.queueMenuEndRow = 0
		h.queueMenuLayout = render.QueueMenuLayout{}
		return rows
	}
	items, opts := h.snapshotPanelItems(h.queuePanelMode)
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
	layout := render.RenderInlinePanelRows(
		items, h.queueSelected, h.queueScroll, h.buffer.Width, maxVisible, h.queueHover, opts, theme,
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
	switch h.queuePanelMode {
	case panelModeTodo:
		text = "↑↓ scroll · click [close] or Esc close"
	case panelModeTasks:
		text = "↑↓ scroll · click [×] or Del stop/remove · click [clear all] · Esc close"
	}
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
		if hit.DelStartCol > 0 && x >= hit.DelStartCol-1 && x <= hit.DelEndCol+1 {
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
	clearTasks := false
	stopTaskID := ""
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
				switch h.queuePanelMode {
				case panelModeQueue:
					if h.reader != nil && h.reader.ClearQueue() > 0 {
						notifyChanged = true
					}
					h.setQueueMenuOpenLocked(false)
					h.paintLocked()
				case panelModeTasks:
					clearTasks = true
					h.setQueueMenuOpenLocked(false)
					h.paintLocked()
				}
			case render.QueueMenuHoverDelete:
				rowOffset := y - h.queueMenuHeaderRow
				switch h.queuePanelMode {
				case panelModeQueue:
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
				case panelModeTasks:
					for _, hit := range h.queueMenuLayout.RowHits {
						if hit.RowOffset == rowOffset {
							stopTaskID = hit.ItemKey
							break
						}
					}
				}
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
	if clearTasks && h.a != nil {
		h.a.ClearTasks()
	}
	if stopTaskID != "" {
		h.stopOrRemoveTask(stopTaskID)
		h.RefreshTasksMenu()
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
	total := h.panelItemCount(h.queuePanelMode)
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
	stopTaskID := ""
	handled := false

	ui.TerminalMu.Lock()
	if h.shouldRenderQueueMenuLocked() {
		switch action {
		case "\x1b":
			h.setQueueMenuOpenLocked(false)
			h.paintLocked()
			handled = true
		case "\x1b[A", "\x1bOA":
			total := h.panelItemCount(h.queuePanelMode)
			if total > 0 {
				h.queueSelected = (h.queueSelected - 1 + total) % total
				h.paintLocked()
			}
			handled = true
		case "\x1b[B", "\x1bOB":
			total := h.panelItemCount(h.queuePanelMode)
			if total > 0 {
				h.queueSelected = (h.queueSelected + 1) % total
				h.paintLocked()
			}
			handled = true
		case "\x1b[3~":
			switch h.queuePanelMode {
			case panelModeQueue:
				items, _ := h.snapshotPanelItems(panelModeQueue)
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
			case panelModeTasks:
				items, _ := h.snapshotPanelItems(panelModeTasks)
				if len(items) > 0 {
					idx := min(max(0, h.queueSelected), len(items)-1)
					stopTaskID = items[idx].Key
				}
				handled = true
			}
		}
	}
	ui.TerminalMu.Unlock()

	if notifyChanged && h.reader != nil {
		h.reader.NotifyQueueChanged()
	}
	if stopTaskID != "" {
		h.stopOrRemoveTask(stopTaskID)
		h.RefreshTasksMenu()
	}
	return handled
}
