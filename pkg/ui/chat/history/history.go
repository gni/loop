package history

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/domain/message"
	"github.com/gni/loop/pkg/terminal"
	"github.com/gni/loop/pkg/ui"
	"github.com/gni/loop/pkg/ui/interceptor"
	"github.com/gni/loop/pkg/ui/render"
	"github.com/gni/loop/pkg/ui/render/chrome"
	"github.com/gni/loop/pkg/ui/render/scrollback"
	"github.com/gni/loop/pkg/ui/style"
	"slices"
)

// ChatHistory owns the rendered chat document. ui.TerminalMu protects the buffer,
// viewport and writer positions. Older session turns and rendered row pages
// are loaded only as needed.
type ChatHistory struct {
	searchScan                                      *historySearchScan
	searchQuery, searchNotice                       string
	searchDraft                                     string
	searchEditing                                   bool
	searchEditingAtomic                             atomic.Bool
	slashMenuOpen                                   bool
	slashMenuOpenAtomic                             atomic.Bool
	slashForced                                     bool
	slashQuery, slashTitle, slashDismissedQuery     string
	slashItems                                      []chrome.SlashCommandItem
	slashSelected, slashScroll                      int
	slashMenuHeaderRow                              int
	slashMenuStartRow, slashMenuEndRow              int
	slashVisibleStart                               int
	slashExtraCache                                 []chrome.SlashCommandItem
	slashExtraFetched                               time.Time
	slashExtraLoaded                                bool
	queueMenuOpen                                   bool
	queueMenuOpenAtomic                             atomic.Bool
	queuePanelMode                                  inlinePanelMode
	queueSelected, queueScroll                      int
	queueHover                                      chrome.QueueMenuHover
	queueMenuHeaderRow                              int
	queueMenuStartRow, queueMenuEndRow              int
	queueMenuLayout                                 chrome.QueueMenuLayout
	initialLoading, initialOutput                   bool
	initialFilling                                  bool
	initialRows                                     int
	searchRow, searchDirection                      int
	searchPending                                   bool
	previousSink                                    func(agent.Event) error
	stopMouse                                       func()
	sessionID                                       string
	drawn                                           []string
	drawnHint                                       string
	a                                               *agent.Agent
	reader                                          *interceptor.KeyInterceptorReader
	writer                                          *ui.PromptPreservingWriter
	buffer                                          *scrollback.Scrollback
	top                                             int
	browsing, paintPending, captureOnly, needsPaint bool
	source                                          displayHistorySource
	pageJob                                         *historyPageJob
	readyPage                                       *preparedHistoryPage
	pendingOlderRows                                *scrollback.Scrollback
	pendingOlderTurn                                *displayTurn
	pendingUp                                       int
	pendingHome                                     bool
	scrollDirection                                 int
	layoutJob                                       *turnLayoutJob
	layoutScroll                                    int
	turnMu                                          sync.Mutex
	historyStart                                    int
	turnFile                                        *os.File
	turnOffset                                      int64
	historyErr                                      error
	turns                                           []*displayTurn
	active                                          *displayTurn
	appearance                                      appearanceKey
	lastCollapseResults                             bool
	replayPending, allowActiveReplay                bool
	notice                                          string
	hoverCollapsibleRowPlus1                        int
	hoverLatestBtn                                  bool
	latestBtnHit                                    chrome.Hitbox
	resetSequence                                   atomic.Uint64
	closed                                          atomic.Bool
}

func (h *ChatHistory) setSearchEditingLocked(editing bool) {
	h.searchEditing = editing
	h.searchEditingAtomic.Store(editing)
}

type displayTurn struct {
	// Fragment rows remain unchanged until the whole turn is loaded.
	fragment                   *displayTurn
	fragmentHead, fragmentTail bool
	start, end                 int
	messages                   []db.Message
	offset                     int64
	size                       int
	appearance                 appearanceKey
	alternate                  *cachedTurnLayout
	failedLayout               appearanceKey
	collapseOverrides          map[string]bool
	collapsibles               []render.CollapsibleSpan
	collapsiblesWidth          int
	collapsiblesSynced         bool
	liveStreamed               bool
}

func (h *ChatHistory) isNativeScroll() bool {
	if h == nil || h.a == nil {
		return false
	}
	return h.a.LiveSettings().NativeScroll
}

// HasOlder reports whether unloaded older session turns still remain on disk.
func (h *ChatHistory) HasOlder() bool {
	if h == nil || h.closed.Load() {
		return false
	}
	ui.TerminalMu.Lock()
	defer ui.TerminalMu.Unlock()
	return h.hasOlderLocked()
}

// PrintInitialHistory schedules the newest display block without blocking input.
// Earlier blocks remain on disk until prefetch or navigation needs them.
func (h *ChatHistory) PrintInitialHistory() {
	if h.isNativeScroll() {
		ui.TerminalMu.Lock()
		h.captureOnly = false
		h.initialLoading = false
		h.initialFilling = false
		ui.TerminalMu.Unlock()
		if h.reader != nil && h.reader.W != nil {
			ui.RedrawScreen(h.reader.W, h.a, h.reader)
		}
		return
	}
	ui.TerminalMu.Lock()
	defer ui.TerminalMu.Unlock()
	h.printInitialHistoryLocked()
}

func (h *ChatHistory) printInitialHistoryLocked() {
	if h.closed.Load() {
		return
	}
	h.historyStart = h.buffer.Base() + h.writer.PrintLineLocked() - 1
	if h.writer.PendingLineFeedLocked() {
		h.historyStart++
	}
	h.captureOnly = false
	h.initialLoading = h.hasOlderLocked()
	h.initialOutput = false
	h.initialRows = 0
	h.prefetchOlderLocked()
	h.paintLocked()
}

func (h *ChatHistory) SetPageSize(size int) {
	ui.TerminalMu.Lock()
	defer ui.TerminalMu.Unlock()
	if h.buffer != nil && size > 0 {
		h.buffer.SetPageSize(size)
	}
}

func (h *ChatHistory) TotalLoadedLines() int {
	ui.TerminalMu.Lock()
	defer ui.TerminalMu.Unlock()
	if h.buffer != nil {
		return h.buffer.Base() + h.buffer.Height
	}
	return 0
}

type appearanceKey struct {
	theme            string
	syntaxTheme      string
	reasoningEffort  string
	overrides        string
	markdownRender   bool
	bashSyntaxColor  bool
	showThinking     bool
	collapseResults  bool
	showMicroseconds bool
	width            int
}

func (h *ChatHistory) appearanceKey() appearanceKey {
	live := h.a.LiveSettings()
	width := 0
	if live.MarkdownRender && h.buffer != nil {
		width = h.buffer.Width
	}
	return appearanceKey{
		theme:            live.Theme,
		syntaxTheme:      live.SyntaxTheme,
		reasoningEffort:  live.ReasoningEffort,
		markdownRender:   live.MarkdownRender,
		bashSyntaxColor:  live.BashSyntaxColor,
		showThinking:     live.ShowThinking,
		collapseResults:  live.CollapseResults,
		showMicroseconds: live.ShowMicroseconds,
		width:            width,
	}
}

// BeginTurn/FinishTurn retain semantic boundaries only for explicit appearance
// changes. Scrolling, streaming and ordinary redraws use actual display rows.
func (h *ChatHistory) BeginTurn() {
	ui.TerminalMu.Lock()
	h.replayPending = false
	h.searchQuery, h.searchNotice = "", ""
	h.setSearchEditingLocked(false)
	h.searchDraft = ""
	h.searchPending = false
	h.searchScan = nil
	h.searchRow = -1
	wasSlashOpen := h.slashMenuOpen
	needsPaint := h.needsPaint
	h.resetSlashMenuLocked("", "")
	defer ui.TerminalMu.Unlock()
	if h.browsing || wasSlashOpen || needsPaint {
		if h.browsing {
			h.top = h.buffer.Base()
			h.browsing = false
			h.pendingUp = 0
			h.pendingHome = false
			h.layoutScroll = 0
		}
		h.paintLocked()
		if wasSlashOpen {
			h.redrawPromptSeparatorLocked()
		}
	}
	start := h.buffer.Base() + h.writer.PrintLineLocked() - 1
	if h.writer.PendingLineFeedLocked() {
		start++
	}
	turn := &displayTurn{start: start, end: start, appearance: h.appearanceKey()}
	h.turns = append(h.turns, turn)
	h.active = turn
}

func (h *ChatHistory) FinishTurn(messages []db.Message) {
	ui.TerminalMu.Lock()
	defer ui.TerminalMu.Unlock()
	if h.active != nil {
		if messages != nil {
			h.active.messages = message.CloneAll(messages)
		}
		end := h.buffer.Base() + h.writer.PrintLineLocked()
		if !h.writer.PendingLineFeedLocked() && h.writer.PrintColLocked() == 1 && end > h.active.start {
			end--
		}
		h.active.end = end
		h.active.appearance = h.appearanceKey()
		h.active.liveStreamed = true
		h.active.collapsibles = nil
		h.active.collapsiblesSynced = false
		if err := h.archiveTurn(h.active); err != nil {
			h.historyErr = err
		}
		h.active = nil
	}
}

// AdvanceActiveStep seals the completed step of a multi-step turn, runs
// writeGap outside both turns, and opens a fresh active step without altering
// user browsing, search, or slash menu state.
func (h *ChatHistory) AdvanceActiveStep(writeGap func()) {
	if h == nil || h.closed.Load() || h.isNativeScroll() {
		if writeGap != nil {
			writeGap()
		}
		return
	}
	sealed := h.sealActiveStep()
	if writeGap != nil {
		writeGap()
	}
	if sealed {
		h.beginActiveStep()
	}
}

func (h *ChatHistory) sealActiveStep() bool {
	ui.TerminalMu.Lock()
	defer ui.TerminalMu.Unlock()
	if h.closed.Load() || h.isNativeScroll() || h.active == nil || len(h.active.messages) == 0 {
		return false
	}
	turn := h.active
	end := h.buffer.Base() + h.writer.PrintLineLocked()
	// Mid-screen lines advance printLine onto an empty row on trailing LF;
	// exclude that empty row so the inter-step gap remains outside both steps.
	if !h.writer.PendingLineFeedLocked() && h.writer.PrintColLocked() == 1 && end > turn.start {
		end--
	}
	turn.end = end
	turn.appearance = h.appearanceKey()
	turn.liveStreamed = true
	turn.collapsibles = nil
	turn.collapsiblesSynced = false
	if h.writer != nil && h.writer.ConsumeSyntaxRefreshLocked() {
		turn.appearance = appearanceKey{}
	}
	if err := h.archiveTurn(turn); err != nil {
		h.historyErr = err
	}
	h.active = nil
	return true
}

func (h *ChatHistory) beginActiveStep() {
	ui.TerminalMu.Lock()
	defer ui.TerminalMu.Unlock()
	if h.closed.Load() || h.isNativeScroll() || h.active != nil {
		return
	}
	start := h.buffer.Base() + h.writer.PrintLineLocked() - 1
	if h.writer.PendingLineFeedLocked() {
		start++
	}
	turn := &displayTurn{start: start, end: start, appearance: h.appearanceKey()}
	h.turns = append(h.turns, turn)
	h.active = turn
}

func (h *ChatHistory) resizeLocked(width, height int) {
	pasteRows := ui.GetUI().GetPasteLinesOffset()
	bottom := style.ConsoleScrollBottom(height, pasteRows)
	if width == h.buffer.Width && bottom == h.buffer.Height {
		return
	}
	if width != h.buffer.Width {
		for _, turn := range h.turns {
			if turn.alternate != nil {
				_ = turn.alternate.rows.Close()
				turn.alternate = nil
			}
			turn.collapsibles = nil
			turn.collapsiblesSynced = false
		}
	}
	anchors := []*int{&h.historyStart}
	if h.searchScan != nil {
		anchors = append(anchors, &h.searchScan.next)
	}
	if h.searchQuery != "" && h.searchRow >= 0 {
		anchors = append(anchors, &h.searchRow)
	}
	for _, turn := range h.turns {
		anchors = append(anchors, &turn.start, &turn.end)
	}
	col := h.writer.PrintColLocked()
	if h.writer.AutoWrapPendingLocked() {
		col++
	}
	newLine, col, newTop := h.buffer.Resize(width, bottom, h.writer.PrintLineLocked(), col, h.top, anchors...)
	h.top = newTop
	h.writer.SetCursorStateLocked(newLine, min(width, col), col > width)
	h.drawn = nil
	h.needsPaint = true
}

func (h *ChatHistory) ensureNativeBufferLocked(width, bottom int) {
	width, bottom = max(1, width), max(1, bottom)
	if h.buffer == nil {
		h.buffer = scrollback.NewScrollback(width, bottom)
		h.top = 0
		h.drawn = nil
		return
	}
	if h.buffer.Width != width || h.buffer.Height != bottom {
		pLine, pCol := 1, 1
		if h.writer != nil {
			pLine = h.writer.PrintLineLocked()
			pCol = h.writer.PrintColLocked()
		}
		h.buffer.Resize(width, bottom, pLine, pCol, h.buffer.Base())
		h.top = h.buffer.Base()
		h.drawn = nil
	}
}

// SyncNativeScreenLocked synchronizes the native-scroll shadow screen after a
// full-screen redraw and paints any active menu overlay
// without emitting partial scroll regions.
func (h *ChatHistory) SyncNativeScreenLocked(transcript []byte) {
	if h.closed.Load() {
		return
	}
	h.closePagesLocked()
	h.turns = nil
	h.active = nil
	h.historyStart = 0
	h.searchQuery, h.searchNotice = "", ""
	h.setSearchEditingLocked(false)
	h.searchDraft = ""
	h.searchRow = -1
	width, height := ui.GetTerminalSize()
	bottom := style.ConsoleScrollBottom(height, ui.GetUI().GetPasteLinesOffset())
	if h.buffer != nil {
		_ = h.buffer.Close()
	}
	h.buffer = scrollback.NewScrollback(width, bottom)
	h.browsing = false
	h.drawn = nil
	h.drawnHint = ""
	if len(transcript) > 0 {
		_, _ = h.buffer.Write(transcript)
		if h.buffer.Base() > 0 {
			_, _ = h.buffer.Write([]byte("\x1b[3J"))
		}
	}
	h.top = h.buffer.Base()
	h.paintNativeOverlayLocked()
}

func (h *ChatHistory) onNativeBeforeWriteLocked() {
	if h.closed.Load() || !h.isNativeScroll() {
		return
	}
	if h.slashMenuOpen {
		h.resetSlashMenuLocked("", "")
		if h.buffer != nil && len(h.drawn) > 0 && h.reader != nil && h.reader.W != nil {
			baseRows := h.buffer.View(h.buffer.Base())
			scrollback.DrawChatViewportOverlay(h.reader.W, baseRows, h.drawn)
		}
		h.drawn = nil
		if h.drawnHint != "" {
			h.drawnHint = ""
			if h.a != nil && h.reader != nil && h.reader.W != nil {
				live := h.a.LiveSettings()
				theme := style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)
				_, height := ui.GetTerminalSize()
				state := ui.GetUI()
				spinnerFrame, saved := state.CurrentStatsLine()
				pasteOffset := state.GetPasteLinesOffset()
				chrome.DrawStaticStatsLine(h.reader.W, theme, spinnerFrame, saved, height, pasteOffset)
			}
		}
	}
}

func (h *ChatHistory) onNativeOutputLocked(data []byte) {
	if h.closed.Load() || !h.isNativeScroll() || len(data) == 0 {
		return
	}
	width, height := ui.GetTerminalSize()
	bottom := style.ConsoleScrollBottom(height, ui.GetUI().GetPasteLinesOffset())
	h.ensureNativeBufferLocked(width, bottom)
	_, _ = h.buffer.Write(data)
	if h.buffer.Base() > 64 {
		_, _ = h.buffer.Write([]byte("\x1b[3J"))
	}
	h.top = h.buffer.Base()
	h.drawn = nil
}

func (h *ChatHistory) paintNativeOverlayLocked() {
	h.paintNativeOverlayToLocked(nil)
}

func (h *ChatHistory) paintNativeOverlayToLocked(dest io.Writer) {
	h.needsPaint = false
	if dest == nil && h.reader != nil {
		dest = h.reader.W
	}
	if h.closed.Load() || h.captureOnly || dest == nil {
		return
	}
	width, height := ui.GetTerminalSize()
	pasteOffset := ui.GetUI().GetPasteLinesOffset()
	bottom := style.ConsoleScrollBottom(height, pasteOffset)
	h.ensureNativeBufferLocked(width, bottom)

	baseRows := h.buffer.View(h.buffer.Base())
	rows := slices.Clone(baseRows)
	rows = h.decorateChatLocked(rows)

	live := h.a.LiveSettings()
	theme := style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)
	hint := ""
	if h.shouldRenderSlashMenuLocked() {
		hint = h.slashMenuHintLocked(width, theme)
	} else if h.shouldRenderQueueMenuLocked() {
		hint = h.queueMenuHintLocked(width, theme)
	}

	hasOverlay := h.shouldRenderSlashMenuLocked() || h.shouldRenderQueueMenuLocked()
	if hasOverlay || len(h.drawn) > 0 {
		prev := h.drawn
		if prev == nil {
			prev = baseRows
		}
		scrollback.DrawChatViewportOverlay(dest, rows, prev)
		if hasOverlay {
			h.drawn = rows
		} else {
			h.drawn = nil
		}
	}

	if hint != h.drawnHint {
		h.drawnHint = hint
		if hint != "" {
			chrome.DrawStaticStatsLine(dest, theme, "", hint, height, pasteOffset)
		} else {
			spinnerFrame, saved := ui.GetUI().CurrentStatsLine()
			chrome.DrawStaticStatsLine(dest, theme, spinnerFrame, saved, height, pasteOffset)
		}
	}
}

func (h *ChatHistory) paintLocked() {
	h.paintToLocked(nil)
}

func (h *ChatHistory) paintToLocked(dest io.Writer) {
	if h.isNativeScroll() {
		h.paintNativeOverlayToLocked(dest)
		return
	}
	if dest == nil && h.reader != nil {
		dest = h.reader.W
	}
	if dest == nil {
		return
	}
	width, height := ui.GetTerminalSize()
	h.resizeLocked(width, height)
	h.repaintTurnsLocked()
	h.refreshStalePageLocked()
	if !h.browsing {
		h.top = h.buffer.Base()
	}
	h.top = min(max(0, h.top), h.buffer.Base())
	h.browsing = h.browsing && h.top < h.buffer.Base()
	rows := h.buffer.View(h.top)
	rows = h.decorateChatLocked(rows)
	rows = h.searchRowsLocked(rows)
	live := h.a.LiveSettings()
	theme := style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)
	hint := ""
	h.latestBtnHit = chrome.Hitbox{}
	if h.browsing {
		firstRow := h.buffer.FirstContentRow()
		total := max(1, h.buffer.Base()+h.buffer.Height-firstRow)
		startLine := max(1, h.top-firstRow+1)
		endLine := min(total, startLine+len(rows)-1)
		text := fmt.Sprintf("History · lines %d-%d of %d loaded", startLine, endLine, total)
		if h.hasOlderLocked() {
			text += " · more above"
		}
		ui.GetUI().StateMu.Lock()
		approval := ui.GetUI().InApprovalPrompt
		ui.GetUI().StateMu.Unlock()
		if approval {
			text += " · Approval pending · End: choices"
			hint = style.NewStyle().Foreground(theme.TextMuted).Render(style.TruncateCells(text, max(1, width-1)))
		} else {
			btnLabel := "[↓ latest]"
			btnStyle := style.NewStyle().Foreground(theme.Primary).Bold(true)
			if h.hoverLatestBtn {
				btnStyle = style.HoverButtonStyle(theme, theme.Primary)
			}
			sep := " · "
			btnW := style.CellWidth(btnLabel)
			maxPrefix := max(0, width-1-btnW-style.CellWidth(sep))
			mutedStyle := style.NewStyle().Foreground(theme.TextMuted)
			if maxPrefix > 0 {
				prefix := style.TruncateCells(text, maxPrefix)
				prefixW := style.CellWidth(prefix)
				hint = mutedStyle.Render(prefix+sep) + btnStyle.Render(btnLabel)
				statsRow := h.buffer.Height + style.ActivityGapLines + 1
				startCol := prefixW + style.CellWidth(sep) + 1
				h.latestBtnHit = chrome.Hitbox{
					Row:      statsRow,
					StartCol: startCol,
					EndCol:   min(max(1, width-1), startCol+btnW-1),
				}
			} else {
				hint = btnStyle.Render(style.TruncateCells(btnLabel, max(1, width-1)))
				statsRow := h.buffer.Height + style.ActivityGapLines + 1
				h.latestBtnHit = chrome.Hitbox{
					Row:      statsRow,
					StartCol: 1,
					EndCol:   min(max(1, width-1), btnW),
				}
			}
		}
	}
	if h.searchNotice != "" {
		notice := h.searchNotice
		if strings.HasPrefix(notice, "Find: ") && h.searchRow >= 0 {
			notice = h.searchMatchNoticeLocked()
		}
		hint = style.TruncateCells(notice, max(1, width-1))
		h.latestBtnHit = chrome.Hitbox{}
	}
	if h.initialLoading {
		hint = "Loading conversation…"
		h.latestBtnHit = chrome.Hitbox{}
	}
	if h.searchPending {
		hint = style.TruncateCells("Searching conversation… · Esc to cancel", max(1, width-1))
		h.latestBtnHit = chrome.Hitbox{}
	} else if h.pageJob != nil && (h.pendingUp > 0 || h.pendingHome) {
		hint = style.TruncateCells("Loading older messages… · End: latest", max(1, width-1))
		h.latestBtnHit = chrome.Hitbox{}
	}
	if h.searchEditing {
		hint = style.TruncateCells("Search: "+h.searchDraft+" | Enter: find | Esc: cancel", max(1, width-1))
		h.latestBtnHit = chrome.Hitbox{}
	}
	if hint == "" && h.shouldRenderSlashMenuLocked() {
		hint = h.slashMenuHintLocked(width, theme)
	} else if hint == "" && h.shouldRenderQueueMenuLocked() {
		hint = h.queueMenuHintLocked(width, theme)
	}
	if err := errors.Join(h.historyErr, h.buffer.Err()); err != nil {
		hint = style.TruncateCells("history: "+err.Error(), max(1, width-1))
		h.latestBtnHit = chrome.Hitbox{}
	}
	fallbackStats := ""
	if hint == "" {
		spinnerFrame, stats := ui.GetUI().CurrentStatsLine()
		fallbackStats = chrome.FormatStaticStatsContent(spinnerFrame, stats, theme)
	}
	scrollback.DrawChatViewportAtomic(dest, rows, h.drawn, hint, h.drawnHint, fallbackStats)
	h.drawn = rows
	h.drawnHint = hint
	h.needsPaint = false
	h.scheduleLayoutsLocked()
}

func (h *ChatHistory) queuePaintLocked() {
	if h.paintPending || h.captureOnly {
		return
	}
	h.paintPending = true
	time.AfterFunc(16*time.Millisecond, func() {
		ui.TerminalMu.Lock()
		defer ui.TerminalMu.Unlock()
		h.paintPending = false
		if h.closed.Load() {
			return
		}
		ui.GetUI().StateMu.Lock()
		modal := ui.GetUI().InInteractiveMenu || terminal.Default().InAltScreen()
		ui.GetUI().StateMu.Unlock()
		if !modal && (h.browsing || h.needsPaint) {
			h.paintLocked()
		}
	})
}

// RepaintTurns runs on the foreground renderer during an active turn. Replace
// only agent blocks, preserving command listings at their positions.
func (h *ChatHistory) RepaintTurns() {
	ui.TerminalMu.Lock()
	defer ui.TerminalMu.Unlock()
	h.repaintActiveTurnLocked()
}

// RepaintPendingTurn lets the foreground stream consume a resize or appearance
// change without taking a renderer lock from the terminal input/resize thread.
func (h *ChatHistory) RepaintPendingTurn() bool {
	ui.TerminalMu.Lock()
	defer ui.TerminalMu.Unlock()
	if h.closed.Load() || !h.replayPending {
		return false
	}
	h.repaintActiveTurnLocked()
	return true
}

func (h *ChatHistory) repaintActiveTurnLocked() {
	h.replayPending = false
	h.allowActiveReplay = true
	defer func() { h.allowActiveReplay = false }()
	if len(h.turns) > 0 {
		h.turns[len(h.turns)-1].appearance = appearanceKey{}
		h.turns[len(h.turns)-1].failedLayout = appearanceKey{}
	}
	h.paintLocked()
}

func (h *ChatHistory) repaintTurnsLocked() {
	h.resizeLocked(ui.GetTerminalSize())
	h.syncGlobalCollapseChangeLocked()
	live := h.a.LiveSettings()
	theme := style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)
	var cfgSnapshot *config.Config
	cfgLoaded := false
	var replay func(io.Writer, bool, style.UITheme)
	if h.active != nil {
		h.a.CurrentStreamMu.Lock()
		replay = h.a.CurrentStreamReplay
		h.a.CurrentStreamMu.Unlock()
	}

	changed := false
	replayedActive := false
	activeTrailingNewlines := 0
	key := h.appearanceKey()
	attempted := make(map[*displayTurn]bool)
	for {
		viewTop := h.top
		if !h.browsing {
			viewTop = h.buffer.Base()
		}
		i := -1
		for candidate, turn := range h.turns {
			visible := turn == h.active || (turn.end > viewTop && turn.start < viewTop+h.buffer.Height)
			turnKey := turnAppearanceKeyWithBase(key, turn)
			if visible && turn.fragment == nil && turn.appearance != turnKey && !attempted[turn] {
				if turn == h.active && h.reader != nil && h.reader.ActiveTurn.Load() && !h.allowActiveReplay {
					h.replayPending = true
					continue
				}
				i = candidate
				break
			}
		}
		if i < 0 {
			break
		}
		turn := h.turns[i]
		turnKey := turnAppearanceKeyWithBase(key, turn)
		attempted[turn] = true
		if turn != h.active {
			if cached := turn.alternate; cached != nil && cached.key == turnKey && cached.rows.Width == h.buffer.Width {
				h.restoreTurnLayoutLocked(i, cached.rows, turnKey, cached.collapsibles, cached.collapsiblesSynced)
				changed = true
				continue
			}
		}
		replayedActive = true
		messages, err := h.turnMessages(turn)
		if err != nil {
			h.historyErr = fmt.Errorf("load display turn: %w", err)
			continue
		}
		if len(messages) == 0 && (turn != h.active || replay == nil) {
			continue
		}
		rows := h.buffer.NewHistoryPage()
		out := &turnReplayWriter{historyPageWriter: historyPageWriter{rows: rows}}
		rec := newCollapsibleRecorder(rows, func() int { return out.newlines })
		var activeIDs map[string]bool
		var liveStatuses map[string]string
		if turn == h.active && h.a != nil {
			var liveResults []db.Message
			liveResults, activeIDs, liveStatuses = h.a.LiveParallelState()
			if len(liveResults) > 0 {
				existing := make(map[string]bool, len(messages))
				for _, m := range messages {
					if m.Role == "tool" && m.ToolCallID != "" {
						existing[m.ToolCallID] = true
					}
				}
				merged := append([]db.Message(nil), messages...)
				for _, liveMsg := range liveResults {
					if !existing[liveMsg.ToolCallID] {
						merged = append(merged, liveMsg)
					}
				}
				messages = merged
			}
		}
		if len(messages) > 0 {
			if !cfgLoaded {
				cfgLoaded = true
				var cfgErr error
				cfgSnapshot, cfgErr = h.a.Configuration()
				if cfgErr != nil {
					h.historyErr = cfgErr
				}
			}
			ui.PrintSessionHistoryWithOptions(out, messages, theme, cfgSnapshot, activeIDs, liveStatuses, turn.collapseOverrides, rec.onSection)
		}
		if turn == h.active && replay != nil {
			if len(messages) == 0 || messages[len(messages)-1].Role == "user" {
				fmt.Fprintln(out, style.ActivityDivider(theme))
			}
			replay(out, live.CollapseResults, theme)
		}
		if turn == h.active {
			activeTrailingNewlines = out.newlines
		}
		if err := errors.Join(rows.Err(), out.err); err != nil {
			h.historyErr = fmt.Errorf("rebuild display turn: %w", err)
			_ = rows.Close()
			continue
		}
		newSpans := rec.finish(rows.HistoryRowCount())
		changed = true
		start, end, delta, padding := h.swapTurnRowsLocked(i, rows, turnKey, newSpans, turn != h.active, false, false)
		h.adjustTopAfterTurnSwapLocked(start, end, turn.end, delta, padding)
	}
	if !changed {
		h.appearance = h.appearanceKey()
		return
	}
	if h.active != nil && !replayedActive {
		h.appearance = key
		return
	}
	// The stream continues at the end of its block. Local output after a finished
	// block stays in place and remains the writer's current tail.
	h.syncAfterReplayLocked(activeTrailingNewlines)
	h.appearance = h.appearanceKey()
}

func (h *ChatHistory) syncAfterReplayLocked(trailingNewlines int) {
	view := h.buffer.View(h.buffer.Base())
	if h.active != nil {
		relEnd := h.active.end - h.buffer.Base()
		if relEnd > 0 && relEnd < len(view) {
			allBlank := true
			for _, row := range view[relEnd:] {
				if strings.TrimSpace(style.StripAnsi(row)) != "" {
					allBlank = false
					break
				}
			}
			if allBlank {
				view = view[:relEnd]
			}
		}
	}
	transcript := []byte(strings.Join(view, "\r\n"))
	counterTranscript := transcript
	if trailingNewlines > 0 {
		if len(view) < h.buffer.Height {
			transcript = append(transcript, '\r', '\n')
			counterTranscript = transcript
			h.writer.ResetAfterReplayLocked(h.writer.Height(), transcript)
		} else {
			h.writer.ResetAfterReplayLocked(h.writer.Height(), transcript)
			h.writer.SetDeferredLineFeedLocked(trailingNewlines)
			counterTranscript = append(slices.Clone(transcript), '\r', '\n')
		}
	} else {
		h.writer.ResetAfterReplayLocked(h.writer.Height(), transcript)
	}
	if counter, ok := h.a.CurrentWriter().(interface{ ResetAfterReplay([]byte) }); ok {
		counter.ResetAfterReplay(counterTranscript)
	}
}

// RedrawLocked repaints the existing document rather than reconstructing it.
func (h *ChatHistory) RedrawLocked() bool {
	if h.closed.Load() || h.isNativeScroll() {
		return false
	}
	if h.appearance != h.appearanceKey() {
		h.repaintTurnsLocked()
	}
	h.drawn = nil
	h.drawnHint = ""
	h.paintLocked()
	return true
}

// ResizeLocked resizes the scrollback viewport (caller holds ui.TerminalMu).
func (h *ChatHistory) ResizeLocked(width, height int) {
	if h.closed.Load() {
		return
	}
	h.resizeLocked(width, height)
}

// PaintIfNeededLocked repaints the viewport if dirty and active (caller holds ui.TerminalMu).
func (h *ChatHistory) PaintIfNeededLocked() {
	h.PaintIfNeededToLocked(nil)
}

// PaintIfNeededToLocked repaints the viewport into dest if dirty and active (caller holds ui.TerminalMu).
func (h *ChatHistory) PaintIfNeededToLocked(dest io.Writer) {
	if h.closed.Load() || h.captureOnly || !h.needsPaint {
		return
	}
	h.paintToLocked(dest)
}

// DrawnHintLocked returns the active viewport hint text (caller holds ui.TerminalMu).
func (h *ChatHistory) DrawnHintLocked() string {
	if h.closed.Load() {
		return ""
	}
	return h.drawnHint
}

// SetNoticeLocked sets a pending notice while ui.TerminalMu is held.
func (h *ChatHistory) SetNoticeLocked(notice string) {
	h.notice = notice
}

// Writer returns the prompt-preserving writer attached to this history.
func (h *ChatHistory) Writer() *ui.PromptPreservingWriter {
	return h.writer
}
