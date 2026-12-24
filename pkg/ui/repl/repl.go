package repl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/term"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/terminal"
	"github.com/gni/loop/pkg/ui"
	chathistory "github.com/gni/loop/pkg/ui/chat/history"
	"github.com/gni/loop/pkg/ui/commands"
	"github.com/gni/loop/pkg/ui/interceptor"
	"github.com/gni/loop/pkg/ui/render"
	"github.com/gni/loop/pkg/ui/style"
)

func RunREPLContext(ctx context.Context, a *agent.Agent, allowedTools []string, theme style.UITheme, initialSessionID string) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if a.CancelLifetime != nil {
		stop := context.AfterFunc(ctx, a.CancelLifetime)
		defer stop()
	}
	if a.SyncSessionState != nil {
		allowedTools = slices.Clone(a.ToolSelection)
	}

	ui.SetInteractive(true)
	defer ui.SetInteractive(false)

	currentSessionID := initialSessionID
	shell := &manualShell{directory: a.GetWorkspaceRoot()}
	if a.Ephemeral {
		currentSessionID = ""
	}
	if currentSessionID == "" && !a.Ephemeral {
		currentSessionID = db.NewUUID()
		if err := db.SetLatestSessionIDContext(a.Context(), currentSessionID); err != nil {
			fmt.Fprintf(os.Stderr, "warning: could not record active session: %v\n", err)
		}
	}

	var messages []db.Message
	var resumeLoadErr error
	if snap, ok := a.SessionMessagesSnapshot(); ok && len(snap) > 0 {
		messages = snap
	} else {
		dbHistory, err := a.LoadSessionMessages(currentSessionID)
		if err != nil {
			resumeLoadErr = err
		} else if len(dbHistory) > 0 {
			messages = dbHistory
		}
		a.SyncSessionSystemPrompt(&messages, currentSessionID)
	}

	activeTasks := a.CountActiveTasks()

	render.ClearTerminalForStartup(os.Stderr)
	terminal.Default().PushTitle(os.Stderr)
	ui.SetIdleTabTitle(os.Stderr, a, currentSessionID, "")
	ui.SetScrollRegionOffset(style.ConsoleScrollRegionOffset())
	ui.InitStatusBar(os.Stderr)
	a.RefreshPlanStatus()
	exitWarning := ""
	// Registered before history and resize cleanup so they stop drawing first.
	defer func() {
		cancel()
		ui.ShutdownStatusBar(os.Stderr)
		ui.TerminalMu.Lock()
		defer ui.TerminalMu.Unlock()
		if terminal.Default().InAltScreen() {
			ui.ForceExitAlternateScreen(os.Stderr)
			fmt.Fprint(os.Stderr, "\x1b[?7h\x1b[2J\x1b[H")
		} else {
			fmt.Fprint(os.Stderr, terminal.FullCleanupSequence+"\x1b[?7h\x1b[2J\x1b[H")
		}
		terminal.Default().RestoreTitle(os.Stderr)
		if exitWarning != "" {
			fmt.Fprintf(os.Stderr, "%s\r\n", exitWarning)
		}
		if !a.Ephemeral {
			fmt.Fprintf(os.Stderr, "goodbye! to resume this session, run: loop --session %s (or loop --resume)\r\n", render.SanitizeTerminalText(currentSessionID))
		}
	}()
	// Request modified Enter reporting where supported; legacy terminals ignore
	// these sequences and retain Ctrl+N/Alt+Enter/Ctrl+J as newline shortcuts.
	restoreKeys := terminal.Default().BeginEnhancedKeys(os.Stderr)
	defer restoreKeys()

	_, height := ui.GetTerminalSize()
	ppWriter := ui.NewPromptPreservingWriter(os.Stderr, height)
	ppWriter.SetNativeScroll(a.LiveSettings().NativeScroll)
	if uiImpl, ok := a.UI.(*ui.AgentUIImpl); ok {
		uiImpl.PPWriter = ppWriter
	}

	fd := int(os.Stdin.Fd())

	hist := ui.NewCustomHistory()

	kiReader := &interceptor.KeyInterceptorReader{
		InputContext: ctx,
		R:            os.Stdin,
		Agent:        a,
		Theme:        theme,
		W:            os.Stderr,
		Messages:     &messages,
		AllowedTools: allowedTools,
		InputChan:    make(chan byte, 16384),
		ApprovalChan: make(chan byte, 4096),
		InjectChan:   make(chan byte, 256),
		Hist:         hist,
		HistoryIndex: -1,
	}
	configureREPLCallbacks(kiReader, &theme)
	ppWriter.SetFooterRedrawHook(func(dest io.Writer) {
		state := ui.GetUI()
		state.StateMu.Lock()
		state.LastStatusBarText = ""
		state.StateMu.Unlock()
		ui.DrawConsoleStaticControlsLocked(dest, a, kiReader, true)
	})
	chatHistory, historyErr := chathistory.New(a, kiReader, ppWriter, currentSessionID, messages)
	if historyErr != nil {
		fmt.Fprintf(ppWriter, "Could not load older display history: %v\n", historyErr)
	}
	defer chatHistory.Close()
	kiReader.OnChatHistoryInput = chatHistory.FilterInput

	ui.GetUI().SetActiveInputReader(kiReader)
	defer ui.GetUI().SetActiveInputReader(nil)
	restorePaste := terminal.Default().BeginBracketedPaste(os.Stderr)
	defer restorePaste()

	startREPLSystemNotifications(a, kiReader)
	go startREPLRawInputDispatcher(startREPLInputReader(kiReader), kiReader)

	editor := NewPromptEditor(a, hist, kiReader, chatHistory)

	initialPromptTokens, initialCompletionTokens, initialTokensEstimated := interceptor.CalculateActiveTokenUsage(a, messages, allowedTools)
	latestTurnTokens := 0
	if !initialTokensEstimated {
		latestTurnTokens = a.GetLatestAssistantCompletionTokens(messages)
	}

	render.RenderMCPStartupErrors(ppWriter, a.MCPStartupErrors(), theme)
	if resumeLoadErr != nil && currentSessionID != "" {
		fmt.Fprintf(ppWriter, "%s\n", style.NewStyle().Foreground(theme.Warning).Italic(true).Render(
			fmt.Sprintf("warning: could not load session %s: %v", currentSessionID, resumeLoadErr),
		))
	}
	chatHistory.PrintInitialHistory()
	if !a.Ephemeral {
		go func() {
			historyLines, err := db.GetUserHistoryContext(a.Context())
			if err == nil && ctx.Err() == nil {
				hist.RestoreOlder(historyLines)
			}
		}()
	}

	initialLive := a.LiveSettings()
	ui.SetCollapseStatus(initialLive.CollapseResults)
	initialStatusLimit := a.GetStatusContextLimit(initialPromptTokens)
	initCost, initCostKnown := a.CalculateSessionCost(messages)
	ui.UpdateSessionCost(initCost, initCostKnown)
	ui.UpdateStatus(initialLive.Model, initialPromptTokens, initialCompletionTokens, latestTurnTokens, initialStatusLimit, false, 0, activeTasks, initialLive.ShowTokens, initialTokensEstimated)
	ui.DrawStaticPromptSeparator(os.Stderr, initialLive.ShowThinking, initialLive.ReasoningEffort, theme)
	ui.GetUI().StateMu.Lock()
	savedStats := ui.GetUI().LastStatsText
	ui.GetUI().StateMu.Unlock()
	ui.DrawStaticStatsLine(os.Stderr, theme, "", savedStats)
	ui.DrawStatusBar(os.Stderr, theme)
	ui.SetIdleTabTitle(os.Stderr, a, currentSessionID, "")

	defer watchREPLResizes(a, kiReader)()

	var savedDraft string
	var savedDraftPastes []string
	var savedDraftBlocks map[string]string

	for {
		if ctx.Err() != nil {
			break
		}
		ui.SetIdleTabTitle(os.Stderr, a, currentSessionID, "")
		promptPrefix := ui.GetPromptSymbol(nil)

		var line string
		var err error
		var attachmentSource *string
		fromQueue := false

		if queued, ok := kiReader.DequeuePrompt(); ok {
			line = queued.Text
			kiReader.PastedLiterals = queued.Pastes
			kiReader.MergePastedCodeBlocks(queued.CodeBlocks)
			fromQueue = true
			kiReader.NotifyQueueChanged()
		} else {
			kiReader.ResetEditorState()

			var uncommitted []byte
			var pastes []string
			var blocks map[string]string
			var cursorRune int
			if savedDraft != "" {
				uncommitted = []byte(savedDraft)
				pastes = savedDraftPastes
				blocks = savedDraftBlocks
				cursorRune = utf8.RuneCountInString(savedDraft)
				savedDraft = ""
				savedDraftPastes = nil
				savedDraftBlocks = nil
			} else {
				uncommitted, pastes, blocks, cursorRune = kiReader.TakeTypeAheadWithBlocksAndPos()
			}
			// A draft already belongs to the editor, not to paste detection.
			// Feed it before live keys without blocking on the injection channel
			// or turning a following Enter into part of a multiline paste.
			if len(uncommitted) > 0 {
				draftText := string(uncommitted)
				totalRunes := utf8.RuneCountInString(draftText)
				cursorRune = min(max(0, cursorRune), totalRunes)
				kiReader.SetPromptDraft(draftText, cursorRune)
				kiReader.PastedLiterals = pastes
				kiReader.MergePastedCodeBlocks(blocks)
				queued := kiReader.QueuePromptPaste(draftText)
				if cursorRune < totalRunes {
					kiReader.SetPendingCursorPos(cursorRune)
					queued = append(queued, []byte(string(interceptor.PromptSetCursorKey))...)
				}
				kiReader.PasteRemaining = append(queued, kiReader.PasteRemaining...)
			} else {
				kiReader.SetPromptDraft("", 0)
			}

			ppWriter.SetPromptCol(1 + style.CellWidth(promptPrefix))
			ui.TerminalMu.Lock()
			ui.DrawConsoleStaticControlsLocked(os.Stderr, a, kiReader, true)
			ui.TerminalMu.Unlock()

			ppWriter.SetCursorHidden(false)

			var errRaw error
			line, err, errRaw = readPromptLineRaw(fd, editor, kiReader, chatHistory)
			if errRaw != nil {
				fmt.Fprintf(os.Stderr, "Error setting terminal raw mode: %v\n", errRaw)
				break
			}
			if ctx.Err() != nil {
				break
			}
			if kiReader.PendingSubagentsModal.Swap(false) {
				savedDraft = line
				savedDraftPastes = kiReader.PastedLiterals
				savedDraftBlocks = kiReader.TakePastedCodeBlocks()
				openSubagentsInspectorSync(kiReader)
				continue
			}
		}

		// Sync local theme in case the user cycled themes via ◐ click or Ctrl+Y while editing.
		liveAfterPrompt := a.LiveSettings()
		theme = style.ResolveConfiguredTheme(liveAfterPrompt.Theme, liveAfterPrompt.SyntaxTheme)
		if fromQueue {
			ui.RefreshConsoleAfterTurn(os.Stderr, a, kiReader)
		} else {
			_ = ui.ResetPromptAfterSubmit(os.Stderr, a, ppWriter, theme, promptPrefix)
		}

		if !fromQueue {
			if pasted := kiReader.TakePastedText(); pasted != "" {
				line += pasted
				ui.GetUI().SetPasteLinesOffset(0)
				ui.InitStatusBar(os.Stderr)
			}

			if kiReader.ConsumeCtrlCInterrupted() {
				ui.GetUI().ClearPromptHint()
				kiReader.SetPromptDraft("", 0)
				kiReader.SetPastedText("")
				_ = kiReader.TakePastedCodeBlocks()
				kiReader.ResetTypeAhead()
				kiReader.ClearQueue()
				ui.GetUI().StateMu.Lock()
				ui.GetUI().PasteLinesOffset = 0
				ui.GetUI().State.QueuedPromptsCount = 0
				ui.GetUI().StateMu.Unlock()
				kiReader.Drain()
				refreshREPLStatus(a, messages, allowedTools, kiReader, true)
				continue
			}

			if err != nil {
				if errors.Is(err, io.EOF) && term.IsTerminal(fd) {
					if ui.GetUI().CheckCtrlDConfirmation(3 * time.Second) {
						break
					}
					ui.GetUI().SetCtrlDHint("(Press Ctrl+D again to exit)", 3*time.Second, func() {
						ui.RefreshConsoleAfterPromptCancellation(os.Stderr, a, kiReader)
					})
					continue
				}
				break
			}
		}

		ui.GetUI().ClearPromptHint()
		kiReader.SetPromptDraft("", 0)
		line = hist.GetFull(line)
		commandLine := line
		if source, pasted := interceptor.PastedInputSource(line, kiReader.PastedLiterals); pasted {
			attachmentSource = &source
			commandLine = source
		}
		if blocks := kiReader.TakePastedCodeBlocks(); len(blocks) > 0 {
			line = interceptor.ExpandPromptCodeBlocks(line, blocks)
		}

		trimmedLine := strings.TrimSpace(line)
		if trimmedLine == "" || strings.HasPrefix(commandLine, "/system_event ") {
			continue
		}

		if shouldRecordSessionHistory(trimmedLine) {
			hist.Add(line)
		}

		directCommands := false
		a.LLMProviderMu.RLock()
		if a.Config != nil {
			directCommands = a.Config.DirectCommands
		}
		a.LLMProviderMu.RUnlock()
		if isCmd, _ := parseManualCommand(commandLine, directCommands); isCmd {
			_, cmdStr := parseManualCommand(line, directCommands)
			ui.TerminalMu.Lock()
			ui.DrawConsoleStaticControlsLocked(os.Stderr, a, kiReader, false)
			ui.TerminalMu.Unlock()
			ppWriter.BeginScrollEntry()
			for _, previous := range messages {
				if previous.Role != "system" {
					fmt.Fprintln(ppWriter)
					break
				}
			}
			beforeCount := len(messages)
			chatHistory.BeginTurn()
			shell.execute(cmdStr, line, promptPrefix, a, ppWriter, &messages, currentSessionID, kiReader, theme)
			if len(messages) > beforeCount {
				chatHistory.FinishTurn(messages[beforeCount:])
			} else {
				chatHistory.FinishTurn(nil)
			}
			if kiReader.ApplyPendingCollapse() || kiReader.ConsumePendingThemeRefresh() {
				if a.LiveSettings().NativeScroll {
					ui.RedrawScreen(os.Stderr, a, kiReader)
				} else {
					chatHistory.RepaintTurns()
				}
			}
			refreshREPLStatus(a, messages, allowedTools, kiReader, false)
			continue
		}

		preExpanded, handled, quit := false, false, false
		prevSessionID := currentSessionID
		_ = ui.ConsumeSessionReloaded()
		if attachmentSource == nil || strings.HasPrefix(strings.TrimSpace(commandLine), "/") || commands.IsHelpCommand(commandLine) || commands.IsBuiltinSlashCommand(trimmedLine) {
			line, preExpanded, handled, quit = dispatchREPLSlashCommand(a, line, &messages, allowedTools, &theme, ppWriter, &currentSessionID, hist, kiReader)
		}
		if handled {
			if quit {
				break
			}
			if ui.ConsumeSessionReloaded() {
				if a.SyncSessionState != nil {
					if err := a.SyncSessionState(messages, a.ToolSelection, currentSessionID, false); err != nil {
						fmt.Fprintf(ppWriter, "Could not save session state: %v\n", err)
					}
					live := a.LiveSettings()
					theme = style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)
					kiReader.SetTheme(theme)
					allowedTools = slices.Clone(a.ToolSelection)
					kiReader.SetAllowedTools(allowedTools)
				}
				if err := chatHistory.ResetSession(currentSessionID, messages); err != nil {
					fmt.Fprintf(ppWriter, "Could not load older display history: %v\n", err)
				}
				ui.ResetTabTitleTopic()
				refreshREPLStatus(a, messages, allowedTools, kiReader, false)
				ui.SetIdleTabTitle(os.Stderr, a, currentSessionID, "")
			} else if currentSessionID != prevSessionID {
				if a.SyncSessionState != nil {
					if err := a.SyncSessionState(messages, allowedTools, currentSessionID, true); err != nil {
						fmt.Fprintf(ppWriter, "Could not save session state: %v\n", err)
					}
					live := a.LiveSettings()
					theme = style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)
					kiReader.SetTheme(theme)
				}
				chatHistory.SetSessionID(currentSessionID)
				ui.ResetTabTitleTopic()
				ui.SetIdleTabTitle(os.Stderr, a, currentSessionID, "")
			}
			continue
		}

		kiReader.ActiveTurn.Store(true)
		turnRedrawn := false
		// Consume redraw requests on the foreground renderer so committed
		// history and the current inference form one consistent frame.
		a.OnStreamProgress = func() bool {
			if ui.GetUI().IsInModal() {
				return false
			}
			collapseReplay := kiReader.ApplyPendingCollapse()
			themeReplay := kiReader.ConsumePendingThemeRefresh()
			if a.LiveSettings().NativeScroll {
				if !collapseReplay && !themeReplay {
					return false
				}
				ui.RedrawScreen(os.Stderr, a, kiReader)
				turnRedrawn = true
				return true
			}
			if collapseReplay || themeReplay {
				chatHistory.RepaintTurns()
				liveNow := a.LiveSettings()
				activeTheme := style.ResolveConfiguredTheme(liveNow.Theme, liveNow.SyntaxTheme)
				ui.GetUI().StateMu.Lock()
				ui.GetUI().LastStatusBarText = ""
				ui.GetUI().StateMu.Unlock()
				ui.DrawStatusBar(os.Stderr, activeTheme)
			} else if !chatHistory.RepaintPendingTurn() {
				return false
			}
			turnRedrawn = true
			return true
		}
		a.OnRepaintActiveTurn = func() bool {
			if ui.GetUI().IsInModal() || a.LiveSettings().NativeScroll {
				return false
			}
			_ = kiReader.ApplyPendingCollapse()
			_ = kiReader.ConsumePendingThemeRefresh()
			chatHistory.RepaintTurns()
			turnRedrawn = true
			return true
		}
		a.OnStepBoundary = chatHistory.AdvanceActiveStep
		ppWriter.BeginScrollEntry()
		for _, previous := range messages {
			if previous.Role != "system" {
				ppWriter.EnsureActivityGap()
				break
			}
		}
		chatHistory.BeginTurn()
		renderTurnPromptHeader(ppWriter, a, theme, promptPrefix, line, fromQueue, kiReader)
		executeREPLTurn(a, ppWriter, &messages, line, allowedTools, theme, currentSessionID, fd, kiReader, attachmentSource, preExpanded, fromQueue)
		turnRedrawn = chatHistory.RepaintPendingTurn() || turnRedrawn
		a.OnStreamProgress = nil
		a.OnRepaintActiveTurn = nil
		a.OnStepBoundary = nil
		chatHistory.FinishTurn(nil)
		// Both a deferred Ctrl+O, mid-turn theme switch, and an unsafe live
		// syntax repaint require one authoritative replay after messages settle.
		redrawCollapse := kiReader.ApplyPendingCollapse()
		redrawTheme := kiReader.ConsumePendingThemeRefresh()
		redrawSyntax := ppWriter.ConsumeSyntaxRefresh()
		if redrawTheme {
			liveAfter := a.LiveSettings()
			theme = style.ResolveConfiguredTheme(liveAfter.Theme, liveAfter.SyntaxTheme)
		}
		if a.LiveSettings().NativeScroll {
			if redrawCollapse || redrawTheme {
				ui.RedrawScreen(os.Stderr, a, kiReader)
			}
		} else if turnRedrawn || redrawCollapse || redrawTheme || redrawSyntax {
			chatHistory.RepaintTurns()
		}
		refreshREPLStatus(a, messages, allowedTools, kiReader, false)
		kiReader.ActiveTurn.Store(false)
	}

	if !a.Ephemeral {
		if err := db.SetLatestSessionIDContext(a.Context(), currentSessionID); err != nil {
			exitWarning = fmt.Sprintf("warning: could not save latest session: %v", err)
		}
	}
}

func readPromptLineRaw(fd int, editor *PromptEditor, kiReader *interceptor.KeyInterceptorReader, chatHistory *chathistory.ChatHistory) (line string, err error, rawErr error) {
	oldState, errRaw := term.MakeRaw(fd)
	if errRaw != nil {
		return "", nil, errRaw
	}
	defer func() {
		kiReader.IsAtMainPrompt.Store(false)
		kiReader.SetPromptDraft("", 0)
		chatHistory.CloseSlashMenu()
		if restoreErr := term.Restore(fd, oldState); restoreErr != nil {
			fmt.Fprintf(os.Stderr, "warning: could not restore terminal mode: %v\n", restoreErr)
		}
	}()
	kiReader.IsAtMainPrompt.Store(true)
	line, err = editor.ReadLine()
	return line, err, nil
}
