package history

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/terminal"
	"github.com/gni/loop/pkg/ui"
	"github.com/gni/loop/pkg/ui/input"
	"github.com/gni/loop/pkg/ui/interceptor"
	"github.com/gni/loop/pkg/ui/render/chrome"
	"github.com/gni/loop/pkg/ui/style"
)

func isPromptHoverTarget(t chrome.HoverTarget) bool {
	return t == chrome.HoverCommandsButton || t == chrome.HoverThemeButton || t == chrome.HoverAutoBadge || t == chrome.HoverReasoningBadge || t == chrome.HoverGitBranch
}

func isClickableChromeTarget(t chrome.HoverTarget) bool {
	switch t {
	case chrome.HoverCommandsButton, chrome.HoverThemeButton, chrome.HoverAutoBadge, chrome.HoverReasoningBadge, chrome.HoverCollapseBadge, chrome.HoverQueueBadge, chrome.HoverPlanBadge, chrome.HoverTasksBadge, chrome.HoverSubagentsBadge:
		return true
	default:
		return false
	}
}

func (h *ChatHistory) setHoverPointerShape(shape string) {
	if h.reader == nil || h.reader.W == nil {
		return
	}
	terminal.Default().SetPointerShape(h.reader.W, shape)
}

func (h *ChatHistory) setHoverPointer(clickable bool) {
	if clickable {
		h.setHoverPointerShape("pointer")
		return
	}
	h.setHoverPointerShape("")
}

func (h *ChatHistory) promptAreaMetrics() (chrome.PromptLayoutMetrics, bool) {
	width, height := ui.GetTerminalSize()
	if width <= 0 || height < 4 {
		return chrome.PromptLayoutMetrics{}, false
	}
	state := ui.GetUI()
	state.StateMu.Lock()
	metrics := state.PromptMetrics
	offset := max(0, state.PasteLinesOffset)
	state.StateMu.Unlock()
	if height < 6 {
		offset = 0
	}
	expectedTop := max(1, height-2-offset)
	expectedBottom := height - 2
	if metrics.TopRow == expectedTop && metrics.BottomRow == expectedBottom && metrics.Width == width && metrics.Height == height && metrics.Columns > 0 {
		return metrics, true
	}
	prefix := ui.GetPromptSymbol(nil)
	qLen := 0
	if h != nil && h.reader != nil {
		qLen = h.reader.QueueLen()
	}
	_, fullPrefix := style.FormatPromptWithQueue(style.UITheme{}, prefix, qLen)
	prefixCells := style.CellWidth(fullPrefix)
	return chrome.PromptLayoutMetrics{
		TopRow:        expectedTop,
		BottomRow:     expectedBottom,
		StartRowIndex: 0,
		PrefixCells:   prefixCells,
		Columns:       max(1, width-prefixCells-1),
		Width:         width,
		Height:        height,
	}, true
}

func (h *ChatHistory) isHoverOverPromptArea(x, y int) bool {
	if h == nil || h.closed.Load() || h.isNativeScroll() {
		return false
	}
	metrics, ok := h.promptAreaMetrics()
	if !ok {
		return false
	}
	return x >= 1 && x <= metrics.Width && y >= metrics.TopRow && y <= metrics.BottomRow
}

func (h *ChatHistory) isHoverOverSearchBar(x, y int) bool {
	if h == nil || h.closed.Load() || h.isNativeScroll() || !h.searchEditingAtomic.Load() {
		return false
	}
	width, height := ui.GetTerminalSize()
	if width <= 0 || height < 6 || x < 1 || x > width {
		return false
	}
	ui.TerminalMu.Lock()
	statsRow := 0
	if h.buffer != nil {
		statsRow = h.buffer.Height + style.ActivityGapLines + 1
	}
	ui.TerminalMu.Unlock()
	if statsRow <= 0 {
		offset := max(0, ui.GetUI().GetPasteLinesOffset())
		statsRow = height - 4 - offset
	}
	return y == statsRow
}

func (h *ChatHistory) handlePromptClick(x, y int) (bool, []byte) {
	if h == nil || h.reader == nil || h.closed.Load() || h.isNativeScroll() || h.searchEditingAtomic.Load() {
		return false, nil
	}
	metrics, ok := h.promptAreaMetrics()
	if !ok || x < 1 || x > metrics.Width || y < metrics.TopRow || y > metrics.BottomRow {
		return false, nil
	}
	ui.GetUI().StateMu.Lock()
	activeOp := ui.GetUI().ActiveCancelFunc != nil
	ui.GetUI().StateMu.Unlock()
	if h.reader.ActiveTurn.Load() || activeOp {
		draft, curPos := h.reader.GetTypeAheadDraft()
		if draft == "" {
			return true, nil
		}
		targetPos, hit := chrome.PromptRuneIndexAt(draft, curPos, metrics, x, y)
		if !hit {
			return false, nil
		}
		if h.reader.SetTypeAheadCursorRune(targetPos) {
			h.reader.RedrawTypeAhead()
		}
		return true, nil
	}
	if !h.reader.IsAtMainPrompt.Load() {
		return true, nil
	}
	draft, curPos := h.reader.GetPromptDraft()
	if draft == "" {
		return true, nil
	}
	targetPos, hit := chrome.PromptRuneIndexAt(draft, curPos, metrics, x, y)
	if !hit {
		return false, nil
	}
	h.reader.SetPendingCursorPos(targetPos)
	return true, []byte(string(interceptor.PromptSetCursorKey))
}

func (h *ChatHistory) handleHoverMotion(x, y int) {
	overlayInside, overlayClickable := h.handleSlashMenuHover(x, y)
	if !overlayInside {
		overlayInside, overlayClickable = h.handleQueueMenuHover(x, y)
	}
	if overlayInside {
		state := ui.GetUI()
		hoverChanged, prev := state.SetHoverTarget(chrome.HoverNone)
		ui.TerminalMu.Lock()
		hadCollapsibleHover := h.hoverCollapsibleRowPlus1 != 0 || h.hoverLatestBtn
		h.hoverCollapsibleRowPlus1 = 0
		h.hoverLatestBtn = false
		if hadCollapsibleHover && h.a != nil && h.reader != nil && h.reader.W != nil {
			h.paintLocked()
		}
		if hoverChanged && h.a != nil && h.reader != nil && h.reader.W != nil {
			live := h.a.LiveSettings()
			theme := style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)
			if isPromptHoverTarget(prev) {
				ui.DrawStaticPromptSeparatorLocked(h.reader.W, live.ShowThinking, live.ReasoningEffort, theme)
			}
			if prev == chrome.HoverCollapseBadge || prev == chrome.HoverQueueBadge || prev == chrome.HoverPlanBadge || prev == chrome.HoverTasksBadge || prev == chrome.HoverSubagentsBadge {
				ui.DrawStatusBarLocked(h.reader.W, theme)
			}
			if prev == chrome.HoverQueueBadge {
				ui.DrawConsoleStaticControlsLocked(h.reader.W, h.a, h.reader, true)
			}
		}
		ui.TerminalMu.Unlock()
		h.setHoverPointer(overlayClickable)
		return
	}
	state := ui.GetUI()
	next := state.HitTestChrome(x, y)
	tooltips := h.a == nil || h.a.LiveSettings().HoverTooltips
	if !tooltips && !isClickableChromeTarget(next) {
		next = chrome.HoverNone
	}
	hoverRow := -1
	overLatest := false
	if next == chrome.HoverNone {
		ui.TerminalMu.Lock()
		overLatest = h.browsing && h.latestBtnHit.Row == y && x >= h.latestBtnHit.StartCol && x <= h.latestBtnHit.EndCol
		ui.TerminalMu.Unlock()
		if !overLatest {
			hoverRow = h.hoveredCollapsibleRow(x, y)
		}
	}
	shape := ""
	switch {
	case isClickableChromeTarget(next):
		shape = "pointer"
	case overLatest || hoverRow >= 0:
		shape = "pointer"
	case next == chrome.HoverNone && (h.isHoverOverPromptArea(x, y) || h.isHoverOverSearchBar(x, y)):
		shape = "text"
	}
	h.setHoverPointerShape(shape)
	changed, prev := state.SetHoverTarget(next)
	nextPlus1 := 0
	if hoverRow >= 0 {
		nextPlus1 = hoverRow + 1
	}
	if h.a == nil || h.reader == nil || h.reader.W == nil {
		return
	}
	ui.TerminalMu.Lock()
	defer ui.TerminalMu.Unlock()
	if h.hoverCollapsibleRowPlus1 != nextPlus1 || h.hoverLatestBtn != overLatest {
		h.hoverCollapsibleRowPlus1 = nextPlus1
		h.hoverLatestBtn = overLatest
		h.paintLocked()
	}
	if !changed {
		return
	}
	live := h.a.LiveSettings()
	theme := style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)
	if isPromptHoverTarget(prev) || isPromptHoverTarget(next) {
		ui.DrawStaticPromptSeparatorLocked(h.reader.W, live.ShowThinking, live.ReasoningEffort, theme)
	}
	if prev == chrome.HoverCollapseBadge || next == chrome.HoverCollapseBadge ||
		prev == chrome.HoverQueueBadge || next == chrome.HoverQueueBadge ||
		prev == chrome.HoverPlanBadge || next == chrome.HoverPlanBadge ||
		prev == chrome.HoverTasksBadge || next == chrome.HoverTasksBadge ||
		prev == chrome.HoverSubagentsBadge || next == chrome.HoverSubagentsBadge {
		ui.DrawStatusBarLocked(h.reader.W, theme)
	}
	if prev == chrome.HoverQueueBadge || next == chrome.HoverQueueBadge {
		ui.DrawConsoleStaticControlsLocked(h.reader.W, h.a, h.reader, true)
	}
}

func (h *ChatHistory) reportConfigSaveError(err error) {
	if err == nil || h == nil || h.a == nil {
		return
	}
	msg := fmt.Sprintf("setting updated in memory, but could not save to %s: %v", h.a.SaveConfigPath(), err)
	live := h.a.LiveSettings()
	noticeStyle := ui.NoticeStyle(style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme), msg)
	if hw := h.Writer(); hw != nil && !h.closed.Load() {
		hw.EnsureNewline()
		fmt.Fprintln(hw, noticeStyle.Render(msg))
		return
	}
	if h.reader != nil && h.reader.W != nil {
		fmt.Fprintln(h.reader.W, noticeStyle.Render(msg))
	}
}

func (h *ChatHistory) handleChromeClick(target chrome.HoverTarget) (bool, []byte) {
	if h.a == nil || h.reader == nil {
		return false, nil
	}
	switch target {
	case chrome.HoverCommandsButton:
		return true, h.toggleCommandsButton()
	case chrome.HoverThemeButton:
		h.reader.HandleCtrlY()
		return true, nil
	case chrome.HoverAutoBadge:
		if err := h.a.UpdateLiveSettings(func(next *agent.LiveSettings) {
			next.AutoApprove = !next.AutoApprove
		}); err != nil {
			return false, nil
		}
		saveErr := h.a.SaveConfig()
		live := h.a.LiveSettings()
		theme := style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)
		ui.TerminalMu.Lock()
		ui.DrawStaticPromptSeparatorLocked(h.reader.W, live.ShowThinking, live.ReasoningEffort, theme)
		ui.TerminalMu.Unlock()
		if saveErr != nil {
			h.reportConfigSaveError(saveErr)
		}
		return true, nil
	case chrome.HoverReasoningBadge:
		order := []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}
		if err := h.a.UpdateLiveSettings(func(next *agent.LiveSettings) {
			cur := strings.ToLower(strings.TrimSpace(next.ReasoningEffort))
			if cur == "" || cur == "none" {
				cur = "off"
			}
			nextIdx := 1
			for i, v := range order {
				if v == cur {
					nextIdx = (i + 1) % len(order)
					break
				}
			}
			next.ReasoningEffort = order[nextIdx]
			next.ShowThinking = next.ReasoningEffort != "off"
		}); err != nil {
			return false, nil
		}
		saveErr := h.a.SaveConfig()
		live := h.a.LiveSettings()
		theme := style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)
		ui.TerminalMu.Lock()
		ui.DrawStaticPromptSeparatorLocked(h.reader.W, live.ShowThinking, live.ReasoningEffort, theme)
		ui.TerminalMu.Unlock()
		if saveErr != nil {
			h.reportConfigSaveError(saveErr)
		}
		return true, nil
	case chrome.HoverCollapseBadge:
		if h.reader.ActiveTurn.Load() {
			h.reader.PendingCollapseToggles.Add(1)
			return true, nil
		}
		if err := h.a.UpdateLiveSettings(func(next *agent.LiveSettings) {
			next.CollapseResults = !next.CollapseResults
		}); err != nil {
			return false, nil
		}
		saveErr := h.a.SaveConfig()
		live := h.a.LiveSettings()
		ui.SetCollapseStatus(live.CollapseResults)
		theme := style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)
		ui.TerminalMu.Lock()
		ui.GetUI().StateMu.Lock()
		ui.GetUI().LastStatusBarText = ""
		ui.GetUI().StateMu.Unlock()
		ui.DrawStatusBarLocked(h.reader.W, theme)
		if !h.closed.Load() {
			h.drawn = nil
			h.paintLocked()
		}
		ui.TerminalMu.Unlock()
		if saveErr != nil {
			h.reportConfigSaveError(saveErr)
		}
		return true, nil
	case chrome.HoverQueueBadge:
		if h.reader.QueueLen() == 0 {
			return true, nil
		}
		if !h.isNativeScroll() {
			h.ToggleQueueMenu()
			return true, nil
		}
		if h.reader.IsAtMainPrompt.Load() && !h.reader.ActiveTurn.Load() {
			h.reader.SetPendingLineReplace("/queue")
			return true, append([]byte(string(interceptor.PromptReplaceLineKey)), '\r')
		}
		if h.reader.OnOpenQueueModal != nil {
			h.reader.OnOpenQueueModal()
		}
		return true, nil
	case chrome.HoverPlanBadge:
		if len(h.a.GetTodos()) == 0 {
			return true, nil
		}
		if !h.isNativeScroll() {
			h.ToggleTodoMenu()
			return true, nil
		}
		return true, nil
	case chrome.HoverTasksBadge:
		if len(h.a.ListTasks()) == 0 {
			return true, nil
		}
		if !h.isNativeScroll() {
			h.ToggleTasksMenu()
			return true, nil
		}
		return true, nil
	case chrome.HoverSubagentsBadge:
		if h.reader == nil {
			return true, nil
		}
		if h.reader.IsAtMainPrompt.Load() && !h.reader.ActiveTurn.Load() {
			h.reader.PendingSubagentsModal.Store(true)
			return true, []byte{'\r'}
		}
		if h.reader.OnOpenSubagentsModal != nil {
			h.reader.OnOpenSubagentsModal()
		}
		return true, nil
	default:
		return false, nil
	}
}

func (h *ChatHistory) FilterInput(key []byte) []byte {
	if len(key) == 0 || h.closed.Load() {
		return key
	}
	if h.isNativeScroll() {
		if h.slashMenuOpenAtomic.Load() {
			ui.GetUI().StateMu.Lock()
			blocked := ui.GetUI().InApprovalPrompt || ui.GetUI().InInteractiveMenu || terminal.Default().InAltScreen()
			ui.GetUI().StateMu.Unlock()
			if !blocked {
				switch string(key) {
				case "\r":
					if h.reader != nil && h.reader.ActiveTurn.Load() {
						if handled, emit := h.handleSlashMenuEnter(); handled {
							return emit
						}
					}
				case "\x1b":
					if handled, emit := h.handleSlashMenuEscape(); handled {
						return emit
					}
				}
			}
		}
		return key
	}
	// Fast-path Ctrl+C outside search editing without acquiring ui.TerminalMu so
	// cancellation is never stalled behind heavy disk or Chroma rendering.
	if len(key) == 1 && key[0] == 3 && !h.searchEditingAtomic.Load() {
		return key
	}
	action := string(key)
	mouse := strings.HasPrefix(action, "\x1b[<") || strings.HasPrefix(action, "\x1b[M")
	ui.GetUI().StateMu.Lock()
	approval := ui.GetUI().InApprovalPrompt
	modal := ui.GetUI().InInteractiveMenu || terminal.Default().InAltScreen()
	ui.GetUI().StateMu.Unlock()
	if modal {
		return key
	}
	activeTurn := h.reader != nil && h.reader.ActiveTurn.Load()
	atPrompt := h.reader != nil && h.reader.IsAtMainPrompt.Load()
	if !approval && !activeTurn && !atPrompt {
		if mouse {
			return nil
		}
		return key
	}
	// Fast-path SGR/X10 mouse motion, chrome clicks, and slash menu interactions.
	if mouse {
		if ev, ok := input.ParseMouse(key); ok {
			if ev.Release {
				return nil
			}
			btn, mx, my := ev.Button, ev.X, ev.Y
			if ev.IsMotion() {
				if !approval {
					h.handleHoverMotion(mx, my)
				} else {
					h.setHoverPointer(false)
				}
				return nil
			}
			if !approval {
				switch btn & 0xc3 {
				case 0:
					if hit := ui.GetUI().HitTestChrome(mx, my); hit != chrome.HoverNone {
						if handled, emit := h.handleChromeClick(hit); handled {
							return emit
						}
					}
					if handled, emit := h.handleSlashMenuClick(mx, my); handled {
						return emit
					}
					if h.handleQueueMenuClick(mx, my) {
						return nil
					}
					if btn&28 == 0 {
						if handled, emit := h.handlePromptClick(mx, my); handled {
							return emit
						}
					}
				case 64:
					if h.handleSlashMenuWheel(-1, mx, my) || h.handleQueueMenuWheel(-1, mx, my) {
						return nil
					}
				case 65:
					if h.handleSlashMenuWheel(1, mx, my) || h.handleQueueMenuWheel(1, mx, my) {
						return nil
					}
				}
			}
		} else if len(key) == 6 && strings.HasPrefix(action, "\x1b[M") && key[3] >= 32 {
			rawBtn := int(key[3]) - 32
			mx := int(key[4]) - 32
			my := int(key[5]) - 32
			if rawBtn&64 == 0 && rawBtn&32 != 0 {
				if !approval {
					h.handleHoverMotion(mx, my)
				} else {
					h.setHoverPointer(false)
				}
				return nil
			}
			if rawBtn&64 == 0 && rawBtn&3 == 3 {
				return nil
			}
			if !approval {
				switch rawBtn & 0xc3 {
				case 0:
					if hit := ui.GetUI().HitTestChrome(mx, my); hit != chrome.HoverNone {
						if handled, emit := h.handleChromeClick(hit); handled {
							return emit
						}
					}
					if handled, emit := h.handleSlashMenuClick(mx, my); handled {
						return emit
					}
					if h.handleQueueMenuClick(mx, my) {
						return nil
					}
					if rawBtn&28 == 0 {
						if handled, emit := h.handlePromptClick(mx, my); handled {
							return emit
						}
					}
				case 64:
					if h.handleSlashMenuWheel(-1, mx, my) || h.handleQueueMenuWheel(-1, mx, my) {
						return nil
					}
				case 65:
					if h.handleSlashMenuWheel(1, mx, my) || h.handleQueueMenuWheel(1, mx, my) {
						return nil
					}
				}
			}
		}
	}
	// Approval arrows and shortcuts belong to the choice menu. Bring it back
	// into view before forwarding input; scroll keys must never select a choice.
	if approval && !mouse && !approvalHistoryNavigation(action) {
		ui.TerminalMu.Lock()
		browsing := h.browsing
		ui.TerminalMu.Unlock()
		if browsing {
			h.Latest()
		}
		return key
	}
	if !approval && h.filterSearchInput(key) {
		return nil
	}
	if !approval && !mouse && h.slashMenuOpenAtomic.Load() {
		switch action {
		case "\r":
			// At the main prompt, PromptEditor handles slash-menu Enter synchronously
			// against the exact current line so burst/pasted commands like
			// "/config set <key> <val>\r" cannot race with stale menu state.
			if h.reader != nil && h.reader.ActiveTurn.Load() {
				if handled, emit := h.handleSlashMenuEnter(); handled {
					return emit
				}
			}
		case "\x1b":
			if handled, emit := h.handleSlashMenuEscape(); handled {
				return emit
			}
		case "\x1b[A", "\x1bOA", "\x1b[[A":
			if h.reader != nil && h.reader.ActiveTurn.Load() && h.StepSlashMenu(-1) {
				return nil
			}
		case "\x1b[B", "\x1bOB", "\x1b[[B":
			if h.reader != nil && h.reader.ActiveTurn.Load() && h.StepSlashMenu(1) {
				return nil
			}
		case "\t":
			if h.handleSlashMenuTab() {
				return nil
			}
		}
	}
	if !approval && !mouse && h.queueMenuOpenAtomic.Load() {
		if h.handleQueueMenuKey(action) {
			return nil
		}
	}
	ui.TerminalMu.Lock()
	defer ui.TerminalMu.Unlock()
	h.resizeLocked(ui.GetTerminalSize())
	wasSearching := h.searchPending
	h.searchPending = false
	h.searchScan = nil
	if wasSearching {
		h.searchNotice = "Search stopped"
		h.needsPaint = true
		h.queuePaintLocked()
	}
	delta := 0
	navigation := true
	switch action {
	case "\x1b[5~":
		delta = -max(1, h.buffer.Height-1)
	case "\x1b[6~":
		delta = max(1, h.buffer.Height-1)
	case "\x1b[1;5H":
		action = "top"
	case "\x1b[1;5F":
		action = "latest"
	case "\x1b[H", "\x1bOH", "\x1b[1~", "\x1b[7~":
		if h.browsing || approval {
			action = "top"
		} else {
			navigation = false
		}
	case "\x1b[F", "\x1bOF", "\x1b[4~", "\x1b[8~", "\x1b":
		if h.browsing || h.searchQuery != "" || approval {
			action = "latest"
		} else {
			navigation = false
		}
	default:
		navigation = mouse
		if ev, ok := input.ParseMouse(key); ok && !ev.Release {
			if ev.IsLeftClick() {
				if h.browsing && ev.Y == h.buffer.Height+style.ActivityGapLines+1 {
					action = "latest"
				} else if ev.Y == 1 && h.stickyQuestionVisibleLocked() {
					if ev.X >= max(1, h.buffer.Width-4) {
						action = "next_question"
					} else {
						action = "prev_question"
					}
				} else if !approval && h.handleCollapsibleClickLocked(ev.X, ev.Y) {
					return nil
				}
			}
			delta = ev.WheelDelta() * 3
		}
	}
	if mouse && delta == 0 && action != "latest" && action != "prev_question" && action != "next_question" {
		return nil
	}
	oldTop := h.currentViewTopLocked()
	switch {
	case action == "latest":
		h.hoverLatestBtn = false
		h.latestBtnHit = chrome.Hitbox{}
		h.searchQuery, h.searchNotice = "", ""
		h.setSearchEditingLocked(false)
		h.searchDraft = ""
		h.scrollDirection = 0
		h.pendingUp = 0
		h.pendingHome = false
		h.layoutScroll = 0
		h.top = h.buffer.Base()
		h.browsing = false
	case action == "prev_question":
		h.scrollDirection = 0
		h.layoutScroll = 0
		h.stepQuestionLocked(-1, &oldTop)
		h.buffer.Prefetch(h.top, -1)
		h.browsing = h.top < h.buffer.Base()
	case action == "next_question":
		h.scrollDirection = 0
		h.layoutScroll = 0
		h.stepQuestionLocked(1, &oldTop)
		h.buffer.Prefetch(h.top, 1)
		h.browsing = h.top < h.buffer.Base()
	case action == "top":
		h.scrollToTopLocked(&oldTop)
	case delta != 0:
		oldTop = h.scrollByLocked(delta)
	default:
		if !navigation {
			h.scrollDirection = 0
			h.pendingUp = 0
			h.pendingHome = false
			h.layoutScroll = 0
		}
	}
	if h.top != oldTop || action == "latest" || action == "prev_question" || action == "next_question" {
		if !h.browsing {
			h.paintLocked()
		} else {
			h.queuePaintLocked()
		}
	}
	if navigation {
		return nil
	}
	return key
}

func (h *ChatHistory) currentViewTopLocked() int {
	if h.buffer == nil {
		return 0
	}
	if !h.browsing {
		return h.buffer.Base()
	}
	return min(max(0, h.top), h.buffer.Base())
}

func (h *ChatHistory) minimumTopLocked() int {
	minimum := h.buffer.FirstContentRow()
	if h.hasOlderLocked() {
		minimum = max(minimum, h.historyStart)
	}
	return minimum
}

func (h *ChatHistory) scrollToTopLocked(oldTop *int) {
	h.hoverCollapsibleRowPlus1 = 0
	if !h.browsing {
		h.top = h.buffer.Base()
	}
	h.scrollDirection = 0
	h.layoutScroll = 0
	advanced := false
	if h.readyPage != nil {
		added := h.applyOlderPageLocked()
		if oldTop != nil {
			*oldTop += added
		}
		advanced = added > 0
	}
	if h.hasOlderLocked() {
		h.prefetchOlderLocked()
	}
	minimum := h.minimumTopLocked()
	h.top = minimum
	h.pendingUp = 0
	h.pendingHome = h.hasOlderLocked() && !advanced
	h.buffer.Prefetch(h.top, -1)
	h.browsing = h.top < h.buffer.Base()
	if (h.pendingUp > 0 || h.pendingHome) && h.pageJob != nil {
		h.needsPaint = true
		h.queuePaintLocked()
	}
}

func (h *ChatHistory) scrollByLocked(delta int) (oldTop int) {
	h.hoverCollapsibleRowPlus1 = 0
	if delta == 0 || h.buffer == nil {
		return h.currentViewTopLocked()
	}
	if !h.browsing {
		h.top = h.buffer.Base()
	}
	if delta < 0 {
		h.scrollDirection = -1
	} else {
		h.scrollDirection = 1
	}
	if (delta > 0 && h.layoutScroll < 0) || (delta < 0 && h.layoutScroll > 0) {
		h.layoutScroll = 0
	}
	oldTop = h.top
	if delta > 0 {
		h.pendingUp = 0
		h.pendingHome = false
	} else {
		if h.readyPage != nil && h.top+delta <= h.historyStart+h.prefetchMarginLocked() {
			added := h.applyOlderPageLocked()
			oldTop += added
		}
		if h.hasOlderLocked() && h.top+delta <= h.historyStart+h.prefetchMarginLocked() {
			h.prefetchOlderLocked()
		}
	}
	minimum := h.minimumTopLocked()
	if delta < 0 && h.hasOlderLocked() {
		h.pendingUp += max(0, minimum-(h.top+delta))
	}
	h.top = min(h.buffer.Base(), max(minimum, h.top+delta))
	h.top = h.limitLayoutScrollLocked(oldTop, h.top)
	h.buffer.Prefetch(h.top, delta)
	h.browsing = h.top < h.buffer.Base()
	if h.layoutScroll != 0 {
		h.scheduleLayoutsLocked()
	}
	if (h.pendingUp > 0 || h.pendingHome) && h.pageJob != nil {
		h.needsPaint = true
		h.queuePaintLocked()
	}
	return oldTop
}

func (h *ChatHistory) stepQuestionLocked(dir int, oldTop *int) {
	if h.buffer == nil {
		return
	}
	anchors := h.buffer.QuestionAnchors()
	if dir < 0 {
		idx := h.activeQuestionIndexLocked(anchors)
		if (len(anchors) == 0 || idx <= 0) && h.hasOlderLocked() {
			added := 0
			if h.readyPage != nil {
				added = h.applyOlderPageLocked()
			} else {
				added = h.loadOlderLocked()
			}
			if added > 0 {
				h.top += added
				if oldTop != nil {
					*oldTop += added
				}
			}
			if h.hasOlderLocked() {
				h.prefetchOlderLocked()
			}
			anchors = h.buffer.QuestionAnchors()
		}
	}
	if len(anchors) == 0 {
		return
	}
	idx := max(h.activeQuestionIndexLocked(anchors), 0)
	targetIdx := idx
	if dir < 0 {
		if idx > 0 {
			targetIdx = idx - 1
		} else {
			targetIdx = len(anchors) - 1
		}
	} else {
		targetIdx = (idx + 1) % len(anchors)
	}
	minimum := h.buffer.FirstContentRow()
	if h.hasOlderLocked() {
		minimum = max(minimum, h.historyStart)
	}
	maxBrowsingTop := max(minimum, h.buffer.Base()-1)
	// Land one row past PromptRow so the sticky header pins the question on row 0
	// while the assistant response begins immediately on row 1 without duplicating "> <question>".
	h.top = min(maxBrowsingTop, max(minimum, anchors[targetIdx].PromptRow+1))
}

// Reserve only explicit history navigation while an approval is pending.
// In particular, Escape still cancels and Up/Down still move the selection.
func approvalHistoryNavigation(key string) bool {
	switch key {
	case "\x1b[5~", "\x1b[6~", "\x1b[1;5H", "\x1b[1;5F",
		"\x1b[H", "\x1bOH", "\x1b[1~", "\x1b[7~",
		"\x1b[F", "\x1bOF", "\x1b[4~", "\x1b[8~":
		return true
	}
	return false
}

// Search input stays out of the prompt so an unfinished message survives.
func (h *ChatHistory) filterSearchInput(key []byte) bool {
	if h.reader == nil || !h.reader.IsAtMainPrompt.Load() {
		return false
	}
	ui.TerminalMu.Lock()
	action := string(key)
	if action == "\x06" {
		h.setSearchEditingLocked(true)
		h.searchDraft = h.searchQuery
		h.searchPending = false
		h.searchScan = nil
		h.paintLocked()
		ui.TerminalMu.Unlock()
		return true
	}
	if !h.searchEditing {
		query := h.searchQuery
		ui.TerminalMu.Unlock()
		if query != "" && (action == "\x0e" || action == "\x10") {
			direction := 1
			if action == "\x10" {
				direction = -1
			}
			if err := h.Find("", direction); err != nil {
				ui.TerminalMu.Lock()
				h.searchNotice = err.Error()
				h.paintLocked()
				ui.TerminalMu.Unlock()
			}
			return true
		}
		return false
	}
	switch action {
	case "\r", "\n":
		query := h.searchDraft
		h.setSearchEditingLocked(false)
		h.paintLocked()
		ui.TerminalMu.Unlock()
		if query != "" {
			if err := h.Find(query, 0); err != nil {
				ui.TerminalMu.Lock()
				h.searchNotice = err.Error()
				h.paintLocked()
				ui.TerminalMu.Unlock()
			}
		} else {
			ui.TerminalMu.Lock()
			h.searchQuery, h.searchNotice = "", ""
			h.searchRow = -1
			h.searchPending = false
			h.searchScan = nil
			h.paintLocked()
			ui.TerminalMu.Unlock()
		}
		return true
	case "\x1b[F", "\x1bOF", "\x1b[4~", "\x1b[8~", "\x1b[1;5F":
		ui.TerminalMu.Unlock()
		h.Latest()
		return true
	case "\x1b", "\x03":
		h.setSearchEditingLocked(false)
	case "\x7f", "\x08":
		if h.searchDraft != "" {
			_, size := utf8.DecodeLastRuneInString(h.searchDraft)
			h.searchDraft = h.searchDraft[:len(h.searchDraft)-size]
		}
	case "\x15":
		h.searchDraft = ""
	default:
		if strings.HasPrefix(action, "\x1b[200~") && strings.HasSuffix(action, "\x1b[201~") {
			action = strings.TrimSuffix(strings.TrimPrefix(action, "\x1b[200~"), "\x1b[201~")
			action = strings.Join(strings.Fields(action), " ")
		}
		if !strings.HasPrefix(action, "\x1b") {
			for _, r := range action {
				if r >= 32 && r != 127 {
					h.searchDraft += string(r)
				}
			}
		}
	}
	h.paintLocked()
	ui.TerminalMu.Unlock()
	return true
}
