package ui

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/domain/evidence"
	domaintool "github.com/gni/loop/pkg/domain/tool"
	"github.com/gni/loop/pkg/lifecycle"
	"github.com/gni/loop/pkg/terminal"
	"github.com/gni/loop/pkg/ui/interactive"
	"github.com/gni/loop/pkg/ui/interceptor"
	"github.com/gni/loop/pkg/ui/render"
	"github.com/gni/loop/pkg/ui/render/chrome"
	"github.com/gni/loop/pkg/ui/render/stream"
	"github.com/gni/loop/pkg/ui/style"
)

// ChatHistoryController is the control-plane interface between AgentUIImpl and
// the chat history viewport subsystem (pkg/ui/chat/history).
type ChatHistoryController interface {
	Close()
	Find(query string, direction int) error
	Latest()
	SetNotice(notice string)
	SetNoticeLocked(notice string)
	SetPageSize(size int)
	RedrawLocked() bool
	RepaintTurns()
	SyncNativeScreenLocked(transcript []byte)
	ResizeLocked(width, height int)
	PaintIfNeededLocked()
	PaintIfNeededToLocked(dest io.Writer)
	DrawnHintLocked() string
	Writer() *PromptPreservingWriter
	ResetSession(id string, initial []db.Message) error
	SlashMenuActive() bool
	StepSlashMenu(delta int) bool
	SyncSlashMenu(draft string)
	CloseSlashMenu()
	OpenQueueMenu() bool
	ToggleQueueMenu() bool
	CloseQueueMenu()
	RefreshQueueMenu()
	OpenTodoMenu() bool
	ToggleTodoMenu() bool
	RefreshTodoMenu()
	OpenTasksMenu() bool
	ToggleTasksMenu() bool
	RefreshTasksMenu()
}

// AgentUIImpl implements agent.AgentUI and encapsulates the state of the TUI.
type AgentUIImpl struct {
	Config      *config.Config
	Theme       style.UITheme
	SessionID   string
	PPWriter    *PromptPreservingWriter
	ChatHistory ChatHistoryController

	ActiveCancelFunc      context.CancelFunc
	PasteLinesOffset      int
	ActiveInputReader     io.Reader
	InApprovalPrompt      bool
	InInteractiveMenu     bool
	activeModalOwned      bool
	modalClosed           chan struct{}
	SessionReloaded       bool
	State                 StatusBarState
	LastH                 int
	LastPasteLinesOffset  int
	Enabled               bool
	ScrollRegionOffset    int
	CollapseResults       bool
	LastStatsText         string
	ActivityStatsText     string
	LiveSpinnerFrame      string
	LiveStatsText         string
	LastStatusBarText     string
	PromptHint            string
	ActiveThemeName       string
	HoverTarget           chrome.HoverTarget
	SlashMenuOpen         bool
	PromptHitboxes        []chrome.Hitbox
	PromptMetrics         chrome.PromptLayoutMetrics
	QueueHitbox           *chrome.Hitbox
	StatusHitbox          *chrome.Hitbox
	StatusQueueHitbox     *chrome.Hitbox
	StatusPlanHitbox      *chrome.Hitbox
	StatusTasksHitbox     *chrome.Hitbox
	StatusSubagentsHitbox *chrome.Hitbox
	LastCtrlD             time.Time
	CtrlDTimer            *time.Timer
	promptHintTimer       *time.Timer
	promptHintSeq         uint64

	StateMu sync.Mutex
}

// NewAgentUI initializes a new TUI instance and registers it as the active UI.
func NewAgentUI(cfg *config.Config, theme style.UITheme) *AgentUIImpl {
	activeThemeName := "clear"
	if cfg != nil {
		if canon := style.CanonicalThemeName(cfg.Theme); canon != "" {
			activeThemeName = canon
		}
	}
	uiImpl := &AgentUIImpl{
		Config:          cfg,
		Theme:           theme,
		CollapseResults: cfg != nil && cfg.CollapseResults,
		ActiveThemeName: activeThemeName,
	}
	if cfg != nil {
		uiImpl.State.ShowTokens = cfg.ShowTokens
		uiImpl.State.HideWorkspace = !cfg.ShowWorkspace
		uiImpl.State.HideSession = !cfg.ShowSession
		uiImpl.State.Model = cfg.Model
	}
	setActiveUI(uiImpl)

	lifecycle.Default().OnCancel(func() bool {
		if IsInteractiveMode() {
			return uiImpl.CancelActiveOperation()
		}
		return false
	})
	lifecycle.Default().OnShutdown(func() {
		if h := uiImpl.GetChatHistory(); h != nil {
			h.Close()
		}
		uiImpl.ShutdownStatusBar(os.Stderr)
	})

	return uiImpl
}

func (ui *AgentUIImpl) GetPasteLinesOffset() int {
	ui.StateMu.Lock()
	defer ui.StateMu.Unlock()
	return ui.PasteLinesOffset
}

func (ui *AgentUIImpl) SetPasteLinesOffset(offset int) {
	ui.StateMu.Lock()
	ui.PasteLinesOffset = offset
	ui.StateMu.Unlock()
}

func (ui *AgentUIImpl) GetChatHistory() ChatHistoryController {
	ui.StateMu.Lock()
	defer ui.StateMu.Unlock()
	return ui.ChatHistory
}

func (ui *AgentUIImpl) SetChatHistory(h ChatHistoryController) {
	ui.StateMu.Lock()
	ui.ChatHistory = h
	ui.StateMu.Unlock()
}

func (ui *AgentUIImpl) ClearChatHistoryIf(h ChatHistoryController) {
	ui.StateMu.Lock()
	if ui.ChatHistory == h {
		ui.ChatHistory = nil
	}
	ui.StateMu.Unlock()
}

func (ui *AgentUIImpl) GetActiveInputReader() io.Reader {
	ui.StateMu.Lock()
	defer ui.StateMu.Unlock()
	return ui.ActiveInputReader
}

func (ui *AgentUIImpl) SetActiveInputReader(r io.Reader) {
	ui.StateMu.Lock()
	ui.ActiveInputReader = r
	ui.StateMu.Unlock()
}

func (ui *AgentUIImpl) CancelActiveOperation() bool {
	ui.StateMu.Lock()
	cancel := ui.ActiveCancelFunc
	ui.StateMu.Unlock()
	if cancel != nil {
		cancel()
		return true
	}
	return false
}

func (ui *AgentUIImpl) SetCollapseStatus(collapsed bool) {
	ui.StateMu.Lock()
	ui.CollapseResults = collapsed
	ui.StateMu.Unlock()
}

// IsNativeScroll reports whether native terminal scrollback mode is enabled.
func (ui *AgentUIImpl) IsNativeScroll() bool {
	if ui == nil {
		return false
	}
	ui.StateMu.Lock()
	defer ui.StateMu.Unlock()
	return ui.Config != nil && ui.Config.NativeScroll
}

func (ui *AgentUIImpl) bashSyntaxColorEnabled() bool {
	if ui == nil {
		return true
	}
	ui.StateMu.Lock()
	defer ui.StateMu.Unlock()
	return ui.Config == nil || ui.Config.BashSyntaxColor
}

// SyncLiveConfig updates the UI's immutable config snapshot without touching
// TerminalMu, so live keyboard/click toggles never deadlock or race with readers.
func (ui *AgentUIImpl) SyncLiveConfig(cfg *config.Config) {
	ui.StateMu.Lock()
	ui.Config = cfg
	if cfg != nil {
		ui.Theme = style.ResolveConfiguredTheme(cfg.Theme, cfg.SyntaxTheme)
		if canon := style.CanonicalThemeName(cfg.Theme); canon != "" {
			ui.ActiveThemeName = canon
		}
		ui.CollapseResults = cfg.CollapseResults
		ui.State.ShowTokens = cfg.ShowTokens
		ui.State.HideWorkspace = !cfg.ShowWorkspace
		ui.State.HideSession = !cfg.ShowSession
	}
	ui.LastStatusBarText = ""
	ui.StateMu.Unlock()
}

func (ui *AgentUIImpl) SetConfig(cfg *config.Config) {
	ui.StateMu.Lock()
	ui.Config = cfg
	nativeScroll := false
	pp := ui.PPWriter
	if cfg != nil {
		ui.Theme = style.ResolveConfiguredTheme(cfg.Theme, cfg.SyntaxTheme)
		if canon := style.CanonicalThemeName(cfg.Theme); canon != "" {
			ui.ActiveThemeName = canon
		}
		ui.State.ShowTokens = cfg.ShowTokens
		ui.State.HideWorkspace = !cfg.ShowWorkspace
		ui.State.HideSession = !cfg.ShowSession
		ui.State.Model = cfg.Model
		ui.CollapseResults = cfg.CollapseResults
		nativeScroll = cfg.NativeScroll
		if nativeScroll {
			ui.HoverTarget = chrome.HoverNone
		}
	}
	ui.LastStatusBarText = ""
	ui.StateMu.Unlock()
	TerminalMu.Lock()
	terminal.Default().SetMouseEnabled(!nativeScroll)
	terminal.Default().SetMouseMotion(!nativeScroll)
	if pp != nil {
		pp.setNativeScrollLocked(nativeScroll)
	}
	TerminalMu.Unlock()
}

// SetActiveThemeName updates the canonical UI theme label displayed by prompt chrome
// and re-tints cached stats text so the bottom stats line switches colors immediately.
func (ui *AgentUIImpl) SetActiveThemeName(name string) {
	canon := style.CanonicalThemeName(name)
	if canon == "" {
		return
	}
	resolved := style.GetTheme(canon)
	ui.StateMu.Lock()
	ui.ActiveThemeName = canon
	ui.Theme = resolved
	if ui.LastStatsText != "" {
		plain := style.StripAnsi(ui.LastStatsText)
		ui.LastStatsText = style.NewStyle().Foreground(resolved.TextMuted).Render(plain)
	}
	ui.StateMu.Unlock()
}

// HitTestChrome checks 1-based terminal coordinates against active UI chrome hitboxes.
func (ui *AgentUIImpl) HitTestChrome(x, y int) chrome.HoverTarget {
	ui.StateMu.Lock()
	defer ui.StateMu.Unlock()
	if hit := chrome.HitTest(ui.PromptHitboxes, x, y); hit != chrome.HoverNone {
		return hit
	}
	if ui.QueueHitbox != nil && ui.QueueHitbox.Row == y && x >= ui.QueueHitbox.StartCol && x <= ui.QueueHitbox.EndCol {
		return ui.QueueHitbox.Target
	}
	if ui.StatusHitbox != nil && ui.StatusHitbox.Row == y && x >= ui.StatusHitbox.StartCol && x <= ui.StatusHitbox.EndCol {
		return ui.StatusHitbox.Target
	}
	if ui.StatusQueueHitbox != nil && ui.StatusQueueHitbox.Row == y && x >= ui.StatusQueueHitbox.StartCol && x <= ui.StatusQueueHitbox.EndCol {
		return ui.StatusQueueHitbox.Target
	}
	if ui.StatusPlanHitbox != nil && ui.StatusPlanHitbox.Row == y && x >= ui.StatusPlanHitbox.StartCol && x <= ui.StatusPlanHitbox.EndCol {
		return ui.StatusPlanHitbox.Target
	}
	if ui.StatusTasksHitbox != nil && ui.StatusTasksHitbox.Row == y && x >= ui.StatusTasksHitbox.StartCol && x <= ui.StatusTasksHitbox.EndCol {
		return ui.StatusTasksHitbox.Target
	}
	if ui.StatusSubagentsHitbox != nil && ui.StatusSubagentsHitbox.Row == y && x >= ui.StatusSubagentsHitbox.StartCol && x <= ui.StatusSubagentsHitbox.EndCol {
		return ui.StatusSubagentsHitbox.Target
	}
	return chrome.HoverNone
}

// SetHoverTarget updates the active hover target and reports whether it changed.
func (ui *AgentUIImpl) SetHoverTarget(next chrome.HoverTarget) (changed bool, prev chrome.HoverTarget) {
	ui.StateMu.Lock()
	defer ui.StateMu.Unlock()
	prev = ui.HoverTarget
	if prev == next {
		return false, prev
	}
	ui.HoverTarget = next
	if prev == chrome.HoverCollapseBadge || next == chrome.HoverCollapseBadge ||
		prev == chrome.HoverQueueBadge || next == chrome.HoverQueueBadge ||
		prev == chrome.HoverPlanBadge || next == chrome.HoverPlanBadge ||
		prev == chrome.HoverTasksBadge || next == chrome.HoverTasksBadge ||
		prev == chrome.HoverSubagentsBadge || next == chrome.HoverSubagentsBadge {
		ui.LastStatusBarText = ""
	}
	return true, prev
}

// SetSlashMenuOpen records whether the inline slash-command dropdown is currently visible.
func (ui *AgentUIImpl) SetSlashMenuOpen(open bool) bool {
	ui.StateMu.Lock()
	defer ui.StateMu.Unlock()
	changed := ui.SlashMenuOpen != open
	ui.SlashMenuOpen = open
	return changed
}

func (ui *AgentUIImpl) SetScrollRegionOffset(offset int) {
	ui.StateMu.Lock()
	ui.ScrollRegionOffset = offset
	ui.StateMu.Unlock()
}

func (ui *AgentUIImpl) ClearScrollRegionOffset() {
	ui.StateMu.Lock()
	ui.ScrollRegionOffset = 0
	ui.StateMu.Unlock()
}

func (ui *AgentUIImpl) InitStatusBar(w io.Writer) {
	TerminalMu.Lock()
	defer TerminalMu.Unlock()

	_, height := GetTerminalSize()
	ui.StateMu.Lock()
	ui.Enabled = true
	// Shutdown clears the pinned rows. Identical status text must still be
	// painted when returning from a full-screen menu.
	ui.LastStatusBarText = ""
	ui.LastH = height
	nativeScroll := ui.Config != nil && ui.Config.NativeScroll
	ui.StateMu.Unlock()

	if height > 3 && w != nil {
		scrollBottom := style.ConsoleScrollBottom(height, 0)
		var buf bytes.Buffer
		buf.WriteString(terminal.BeginSyncOutput)
		// Print newline and cursor up to ensure we scroll if we are near the bottom
		buf.WriteString("\n\n\x1b[2A")
		// Save cursor, set scroll region, restore cursor to prevent jumping to top
		if nativeScroll {
			buf.WriteString("\x1b7\x1b[r\x1b8")
		} else {
			fmt.Fprintf(&buf, "\x1b7\x1b[1;%dr\x1b8", scrollBottom)
		}
		buf.WriteString(terminal.EndSyncOutput)
		_, _ = w.Write(buf.Bytes())
	}
}

func (ui *AgentUIImpl) ShutdownStatusBar(w io.Writer) {
	TerminalMu.Lock()
	defer TerminalMu.Unlock()

	ui.StateMu.Lock()
	if !ui.Enabled {
		ui.StateMu.Unlock()
		return
	}
	ui.Enabled = false
	pasteOffset := max(0, ui.PasteLinesOffset)
	ui.StateMu.Unlock()

	if w == nil {
		return
	}
	_, height := GetTerminalSize()
	var buf bytes.Buffer
	buf.WriteString(terminal.BeginSyncOutput)
	startRow := max(1, height-4-pasteOffset)
	if height > 0 {
		for row := startRow; row <= height; row++ {
			fmt.Fprintf(&buf, "\x1b[%d;1H\x1b[2K", row)
		}
	}
	// Reset scrolling region (moves cursor to 1,1) and show cursor
	buf.WriteString("\x1b[r\x1b[?25h")
	if height > 4 {
		// Reposition cursor where the cleared UI controls began so goodbye
		// message and shell prompt appear cleanly right below history.
		fmt.Fprintf(&buf, "\x1b[%d;1H", startRow)
	} else if height > 0 {
		fmt.Fprintf(&buf, "\x1b[%d;1H", height)
	}
	buf.WriteString(terminal.EndSyncOutput)
	_, _ = w.Write(buf.Bytes())
}

func (ui *AgentUIImpl) DrawPromptSeparator(w io.Writer, showThinking bool, reasoningEffort string, theme style.UITheme, spinnerFrame string) {
	DrawStaticPromptSeparatorWithSpinner(w, showThinking, reasoningEffort, theme, spinnerFrame)
}

func (ui *AgentUIImpl) NewStreamRenderer(w io.Writer, theme style.UITheme, showThinking bool, streamWrites bool, agentName string) agent.StreamRenderer {
	ui.StateMu.Lock()
	options := stream.StreamOptions{Markdown: true, BashSyntaxColor: true}
	if ui.Config != nil {
		options.Markdown = ui.Config.MarkdownRender
		options.ShowMicroseconds = ui.Config.ShowMicroseconds
		options.BashSyntaxColor = ui.Config.BashSyntaxColor
	}
	ui.StateMu.Unlock()
	hasActiveDraft := func(reader io.Reader) bool {
		ki, ok := reader.(*interceptor.KeyInterceptorReader)
		if !ok || ki == nil {
			return false
		}
		if ta, _ := ki.GetTypeAheadDraft(); ta != "" {
			return true
		}
		if draft, _ := ki.GetPromptDraft(); draft != "" {
			return true
		}
		return ki.GetPastedText() != ""
	}
	options.BeforeWrite = func() {
		ui.StateMu.Lock()
		restore := ui.PasteLinesOffset > 0
		reader := ui.ActiveInputReader
		ui.StateMu.Unlock()
		if !restore || hasActiveDraft(reader) {
			return
		}
		TerminalMu.Lock()
		defer TerminalMu.Unlock()
		ui.StateMu.Lock()
		if ui.PasteLinesOffset == 0 {
			ui.StateMu.Unlock()
			return
		}
		reader = ui.ActiveInputReader
		ui.StateMu.Unlock()
		if hasActiveDraft(reader) {
			return
		}
		ui.StateMu.Lock()
		if ui.PasteLinesOffset == 0 {
			ui.StateMu.Unlock()
			return
		}
		ui.PasteLinesOffset = 0
		ui.LastStatusBarText = ""
		history := ui.ChatHistory
		pp := ui.PPWriter
		inMenu := ui.InInteractiveMenu
		nativeScroll := ui.Config != nil && ui.Config.NativeScroll
		ui.StateMu.Unlock()

		width, height := GetTerminalSize()
		if history != nil && !nativeScroll {
			history.ResizeLocked(width, height)
		} else if pp != nil {
			pp.ResizeLocked(height)
		}
		if height > 3 && !inMenu && !terminal.Default().InAltScreen() {
			scrollBottom := style.ConsoleScrollBottom(height, 0)
			var buf bytes.Buffer
			buf.WriteString(terminal.BeginSyncOutput)
			if nativeScroll {
				buf.WriteString("\x1b7\x1b[r\x1b8")
			} else {
				fmt.Fprintf(&buf, "\x1b7\x1b[1;%dr\x1b8", scrollBottom)
				if history != nil {
					history.PaintIfNeededToLocked(terminal.WrapSyncFrame(&buf))
				}
			}
			buf.WriteString(terminal.EndSyncOutput)
			_, _ = os.Stderr.Write(buf.Bytes())
		}
	}
	sr := stream.NewStreamRenderer(w, theme, showThinking, streamWrites, options)
	return sr
}

func (ui *AgentUIImpl) UpdatePlanStatus(completed, total int) {
	ui.StateMu.Lock()
	changed := ui.State.PlanCompleted != completed || ui.State.PlanTotal != total
	ui.State.PlanCompleted = completed
	ui.State.PlanTotal = total
	canDraw := changed && ui.Enabled && !ui.InApprovalPrompt && !ui.InInteractiveMenu
	themeName := ui.ActiveThemeName
	syntaxTheme := ""
	if ui.Config != nil {
		if themeName == "" {
			themeName = ui.Config.Theme
		}
		syntaxTheme = ui.Config.SyntaxTheme
	}
	history := ui.ChatHistory
	ui.StateMu.Unlock()
	if history != nil {
		history.RefreshTodoMenu()
	}
	if canDraw {
		DrawStatusBar(os.Stderr, style.ResolveConfiguredTheme(themeName, syntaxTheme))
	}
}

func (ui *AgentUIImpl) UpdateTasksStatus(activeCount int) {
	ui.StateMu.Lock()
	changed := ui.State.ActiveTasksCount != activeCount
	ui.State.ActiveTasksCount = activeCount
	canDraw := changed && ui.Enabled && !ui.InApprovalPrompt && !ui.InInteractiveMenu
	themeName := ui.ActiveThemeName
	syntaxTheme := ""
	if ui.Config != nil {
		if themeName == "" {
			themeName = ui.Config.Theme
		}
		syntaxTheme = ui.Config.SyntaxTheme
	}
	history := ui.ChatHistory
	ui.StateMu.Unlock()
	if history != nil {
		history.RefreshTasksMenu()
	}
	if canDraw {
		DrawStatusBar(os.Stderr, style.ResolveConfiguredTheme(themeName, syntaxTheme))
	}
}

func (ui *AgentUIImpl) DrawStatsLine(w io.Writer, theme style.UITheme, spinnerFrame string, statsText string) {
	DrawStaticStatsLine(w, theme, spinnerFrame, statsText)
}

// CurrentStatsLine returns the active stats-row spinner frame and text without
// mutating saved turn stats. Priority: scoped activity banner (e.g. nostop eco
// pause) > live spinner/elapsed frame > last completed turn stats.
func (ui *AgentUIImpl) CurrentStatsLine() (spinnerFrame, text string) {
	ui.StateMu.Lock()
	defer ui.StateMu.Unlock()
	return ui.currentStatsLineLocked()
}

func (ui *AgentUIImpl) currentStatsLineLocked() (spinnerFrame, text string) {
	if ui.ActivityStatsText != "" {
		return "", ui.ActivityStatsText
	}
	if ui.LiveSpinnerFrame != "" || ui.LiveStatsText != "" {
		return ui.LiveSpinnerFrame, ui.LiveStatsText
	}
	return "", ui.LastStatsText
}

// DrawActivityStatsLine scopes a temporary activity label independently of the
// last completed turn. Clearing it restores the active or saved status on redraw.
func (ui *AgentUIImpl) DrawActivityStatsLine(w io.Writer, theme style.UITheme, text string) {
	TerminalMu.Lock()
	defer TerminalMu.Unlock()
	ui.StateMu.Lock()
	ui.ActivityStatsText = text
	ui.StateMu.Unlock()
	RedrawCurrentStatsLineLocked(w, theme)
}

func init() {
	interactive.SetActiveReaderProvider(func() io.Reader {
		ui := getUI()
		if ui != nil {
			return ui.GetActiveInputReader()
		}
		return nil
	})
	interactive.OnApprovalPromptChange(func(in bool) {
		ui := getUI()
		if ui != nil {
			ui.StateMu.Lock()
			ui.InApprovalPrompt = in
			if !in {
				ui.LastStatusBarText = ""
			}
			ui.StateMu.Unlock()
		}
	})
	interactive.OnInteractiveMenuChange(func(in bool) {
		ui := getUI()
		if ui != nil {
			ui.StateMu.Lock()
			if in {
				ui.InInteractiveMenu = true
			} else if !ui.activeModalOwned {
				ui.InInteractiveMenu = false
				ui.LastStatusBarText = ""
			}
			ui.StateMu.Unlock()
		}
	})
}

func (ui *AgentUIImpl) AskForApproval(w io.Writer, theme style.UITheme, allowSession bool) (bool, bool) {
	ui.WaitModalClosed()
	return interactive.AskForApproval(w, theme, allowSession)
}

func (ui *AgentUIImpl) AskForScopedApproval(w io.Writer, theme style.UITheme, scopeLabel string, allowSession bool) agent.ApprovalScope {
	ui.WaitModalClosed()
	return interactive.AskForScopedApproval(w, theme, scopeLabel, allowSession)
}

func (ui *AgentUIImpl) AskUserQuestion(w io.Writer, theme style.UITheme, question string, options []string, recommended string) (string, error) {
	return interactive.AskUserQuestion(w, theme, question, options, recommended)
}

func (ui *AgentUIImpl) AskUserOptionsQuestion(w io.Writer, theme style.UITheme, question string, options []domaintool.AskUserOption, recommended string) (string, error) {
	return interactive.AskUserOptionsQuestion(w, theme, question, options, recommended)
}

func (ui *AgentUIImpl) RenderToolHeader(w io.Writer, theme style.UITheme, toolName string, toolArgs string) {
	ui.StateMu.Lock()
	collapse := ui.CollapseResults
	ui.StateMu.Unlock()
	render.RenderToolHeaderWithOptions(w, theme, toolName, toolArgs, ui.bashSyntaxColorEnabled(), collapse)
}

func (ui *AgentUIImpl) RenderToolOutput(w io.Writer, output string, isError bool, collapseResults bool, theme style.UITheme, toolName string, toolArgs string, bodyWasStreamed bool) {
	render.RenderToolOutputWithOptions(w, output, isError, collapseResults, theme, toolName, toolArgs, bodyWasStreamed, ui.bashSyntaxColorEnabled())
}

func (ui *AgentUIImpl) RenderToolOutputWithStats(w io.Writer, output string, isError bool, collapseResults bool, theme style.UITheme, toolName string, toolArgs string, bodyWasStreamed bool, lineChanges *evidence.LineChanges) {
	render.RenderToolOutputWithStats(w, output, isError, collapseResults, theme, toolName, toolArgs, bodyWasStreamed, ui.bashSyntaxColorEnabled(), lineChanges)
}

func (ui *AgentUIImpl) SetCursorHidden(hidden bool) {
	if ui.PPWriter != nil {
		ui.PPWriter.SetCursorHidden(hidden)
	}
}

func (ui *AgentUIImpl) GetPPWriter() io.Writer {
	if ui.PPWriter != nil {
		return ui.PPWriter
	}
	return nil
}

func (ui *AgentUIImpl) RenderGenerationError(w io.Writer, message string, theme style.UITheme) {
	ui.StateMu.Lock()
	collapse := ui.CollapseResults
	ui.StateMu.Unlock()
	render.RenderFailure(w, message, collapse, theme)
}

// FormatTurnElapsed implements agent.TurnStatusPresenter.
func (ui *AgentUIImpl) FormatTurnElapsed(startTime time.Time, theme style.UITheme, showMicroseconds bool) string {
	now := time.Now()
	timeStr := fmt.Sprintf("%s (%s)", style.FormatElapsedDuration(now.Sub(startTime), showMicroseconds), now.Format("15:04:05"))
	return style.NewStyle().Foreground(theme.TextMuted).Render(timeStr)
}

// FormatCompletionTokensBadge implements agent.TurnStatusPresenter.
func (ui *AgentUIImpl) FormatCompletionTokensBadge(tokens int, theme style.UITheme) string {
	valStr := fmt.Sprintf("%d", tokens)
	if tokens >= 1000 {
		valStr = fmt.Sprintf("%.1fk", float64(tokens)/1000.0)
	}
	muted := style.NewStyle().Foreground(theme.TextMuted)
	val := style.NewStyle().Foreground(theme.Text)
	dot := style.NewStyle().Foreground(theme.Border).Render(" · ")
	return muted.Render("↓ ") + val.Render(valStr) + muted.Render(" out") + dot
}

// FormatSystemNotice implements agent.TurnStatusPresenter.
func (ui *AgentUIImpl) FormatSystemNotice(text, level string, theme style.UITheme) string {
	switch level {
	case "error":
		return style.NewStyle().Foreground(theme.Error).Bold(true).Render(text)
	case "info":
		return style.NewStyle().Foreground(theme.Primary).Italic(true).Render(text)
	default:
		return style.NewStyle().Foreground(theme.TextMuted).Italic(true).Render(text)
	}
}

// IsInModal reports whether an approval prompt, interactive menu, or alt-screen owns the terminal.
func (ui *AgentUIImpl) IsInModal() bool {
	if terminal.Default().InAltScreen() {
		return true
	}
	ui.StateMu.Lock()
	defer ui.StateMu.Unlock()
	return ui.InApprovalPrompt || ui.InInteractiveMenu || ui.activeModalOwned
}

// TryBeginActiveModal claims exclusive interactive modal ownership while an
// active turn or command is running. Returns false if another modal is open.
func (ui *AgentUIImpl) TryBeginActiveModal() bool {
	if terminal.Default().InAltScreen() {
		return false
	}
	ui.StateMu.Lock()
	defer ui.StateMu.Unlock()
	if ui.InApprovalPrompt || ui.InInteractiveMenu || ui.activeModalOwned {
		return false
	}
	ui.activeModalOwned = true
	ui.InInteractiveMenu = true
	ui.modalClosed = make(chan struct{})
	return true
}

// ReleaseActiveModalUI clears modal-blocking flags so the modal goroutine can
// repaint the main screen before EndActiveModal wakes waiting foreground turns.
func (ui *AgentUIImpl) ReleaseActiveModalUI() {
	ui.StateMu.Lock()
	ui.activeModalOwned = false
	ui.InInteractiveMenu = false
	ui.LastStatusBarText = ""
	ui.StateMu.Unlock()
}

// EndActiveModal releases modal ownership acquired via TryBeginActiveModal and
// wakes any foreground turn waiting to restore terminal state.
func (ui *AgentUIImpl) EndActiveModal() {
	ui.StateMu.Lock()
	ui.activeModalOwned = false
	ui.InInteractiveMenu = false
	ui.LastStatusBarText = ""
	ch := ui.modalClosed
	ui.modalClosed = nil
	ui.StateMu.Unlock()
	if ch != nil {
		close(ch)
	}
}

// WaitModalClosed blocks until any active-turn modal opened via
// TryBeginActiveModal finishes closing and cleaning up terminal state.
func (ui *AgentUIImpl) WaitModalClosed() {
	for {
		ui.StateMu.Lock()
		ch := ui.modalClosed
		ui.StateMu.Unlock()
		if ch == nil {
			return
		}
		<-ch
	}
}

// IsTurnActive reports whether a foreground generation turn is currently active.
func (ui *AgentUIImpl) IsTurnActive() bool {
	ui.StateMu.Lock()
	defer ui.StateMu.Unlock()
	return ui.ActiveCancelFunc != nil || ui.State.IsGenerating
}

// SetActiveCancel registers or clears the foreground turn cancellation callback.
func (ui *AgentUIImpl) SetActiveCancel(cancel context.CancelFunc) {
	ui.StateMu.Lock()
	ui.ActiveCancelFunc = cancel
	ui.StateMu.Unlock()
}

// SetPromptHint sets a transient hint message to be displayed at the prompt
// without arming Ctrl+D exit confirmation.
func (ui *AgentUIImpl) SetPromptHint(hint string, d time.Duration, onExpire func()) {
	ui.StateMu.Lock()
	defer ui.StateMu.Unlock()
	if ui.promptHintTimer != nil {
		ui.promptHintTimer.Stop()
		ui.promptHintTimer = nil
	}
	ui.promptHintSeq++
	seq := ui.promptHintSeq
	ui.PromptHint = hint
	if d > 0 && onExpire != nil {
		ui.promptHintTimer = time.AfterFunc(d, func() {
			ui.StateMu.Lock()
			if ui.promptHintSeq == seq {
				ui.PromptHint = ""
				ui.promptHintTimer = nil
				ui.StateMu.Unlock()
				onExpire()
			} else {
				ui.StateMu.Unlock()
			}
		})
	}
}

// SetCtrlDHint shows the exit confirmation hint and arms CheckCtrlDConfirmation.
func (ui *AgentUIImpl) SetCtrlDHint(hint string, d time.Duration, onExpire func()) {
	ui.StateMu.Lock()
	defer ui.StateMu.Unlock()
	if ui.CtrlDTimer != nil {
		ui.CtrlDTimer.Stop()
		ui.CtrlDTimer = nil
	}
	if ui.promptHintTimer != nil {
		ui.promptHintTimer.Stop()
		ui.promptHintTimer = nil
	}
	ui.promptHintSeq++
	ui.PromptHint = hint
	ui.LastCtrlD = time.Now()
	if d > 0 && onExpire != nil {
		targetTime := ui.LastCtrlD
		ui.CtrlDTimer = time.AfterFunc(d, func() {
			ui.StateMu.Lock()
			if ui.LastCtrlD.Equal(targetTime) {
				ui.PromptHint = ""
				ui.LastCtrlD = time.Time{}
				ui.CtrlDTimer = nil
				ui.StateMu.Unlock()
				onExpire()
			} else {
				ui.StateMu.Unlock()
			}
		})
	}
}

// ClearPromptHint cancels any active prompt hint and Ctrl+D confirmation timer.
func (ui *AgentUIImpl) ClearPromptHint() {
	ui.StateMu.Lock()
	defer ui.StateMu.Unlock()
	if ui.promptHintTimer != nil {
		ui.promptHintTimer.Stop()
		ui.promptHintTimer = nil
	}
	if ui.CtrlDTimer != nil {
		ui.CtrlDTimer.Stop()
		ui.CtrlDTimer = nil
	}
	ui.promptHintSeq++
	ui.PromptHint = ""
	ui.LastCtrlD = time.Time{}
}

// CheckCtrlDConfirmation checks if Ctrl+D was pressed within the timeout window.
// If confirmed, it clears the hint state and returns true.
func (ui *AgentUIImpl) CheckCtrlDConfirmation(timeout time.Duration) bool {
	ui.StateMu.Lock()
	defer ui.StateMu.Unlock()
	if !ui.LastCtrlD.IsZero() && time.Since(ui.LastCtrlD) <= timeout {
		if ui.CtrlDTimer != nil {
			ui.CtrlDTimer.Stop()
			ui.CtrlDTimer = nil
		}
		if ui.promptHintTimer != nil {
			ui.promptHintTimer.Stop()
			ui.promptHintTimer = nil
		}
		ui.promptHintSeq++
		ui.PromptHint = ""
		ui.LastCtrlD = time.Time{}
		return true
	}
	return false
}

func syncAgentStatus(a *agent.Agent, theme style.UITheme, calcHistoryTokens func() (int, int, bool)) {
	pTok, cTok, estimated := calcHistoryTokens()
	statusLimit := a.GetStatusContextLimit(pTok)
	live := a.LiveSettings()
	UpdateStatus(live.Model, pTok, cTok, 0, statusLimit, false, 0, GetActiveTasks(a), live.ShowTokens, estimated)
	DrawStatusBar(os.Stderr, theme)
}
