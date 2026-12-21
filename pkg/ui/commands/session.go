package commands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/ui"
	"github.com/gni/loop/pkg/ui/interactive"
	isession "github.com/gni/loop/pkg/ui/interactive/session"
	"github.com/gni/loop/pkg/ui/interceptor"
	"github.com/gni/loop/pkg/ui/style"
)

// Drop transient work before entering another conversation. Failed loads leave
// the current conversation intact because callers run this only after validation.
func resetConversationState(a *agent.Agent, reader *interceptor.KeyInterceptorReader) {
	a.ResetSessionApproval()
	state := ui.GetUI()
	state.StateMu.Lock()
	if reader == nil {
		reader, _ = state.ActiveInputReader.(*interceptor.KeyInterceptorReader)
	}
	state.LastStatsText = ""
	state.State.QueuedPromptsCount = 0
	state.State.CompletionTokens = 0
	state.State.LastTps = 0
	state.State.HasLastTps = false
	state.StateMu.Unlock()
	if reader != nil {
		reader.ResetTypeAhead()
		reader.ClearQueue()
	}
	a.ClearTasks()
	a.ClearSubagentRuns()
	a.SetLastGenerationDuration(0)
	if a.Timing != nil {
		a.Timing.Reset()
	}
	ui.ResetTabTitleTopic()
	a.CurrentStreamMu.Lock()
	a.CurrentStreamBuffer = nil
	a.CurrentStreamReplay = nil
	a.CurrentStreamMu.Unlock()
}

func clearSessionWork(a *agent.Agent, w io.Writer) {
	if err := a.SetTodos(nil); err != nil && w != nil {
		fmt.Fprintf(w, "warning: could not clear todos: %v\n", err)
	}
}

func handleClearCommand(
	a *agent.Agent,
	messages *[]db.Message,
	currentSessionID *string,
	rlHistory interceptor.PromptHistory,
	kiReader *interceptor.KeyInterceptorReader,
	w io.Writer,
) {
	freshMessages := []db.Message{{Role: "system", Content: a.GetSystemPrompt()}}
	if !a.Ephemeral {
		if err := db.ClearSessionContext(a.Context(), *currentSessionID); err != nil {
			fmt.Fprintf(w, "cannot clear session: %v\n", err)
			return
		}
	}
	resetConversationState(a, kiReader)
	clearSessionWork(a, w)
	id := ""
	if currentSessionID != nil {
		id = *currentSessionID
	}
	a.MessagesMu.Lock()
	*messages = freshMessages
	a.MessagesMu.Unlock()
	a.SyncSessionSystemPrompt(messages, "")
	if a.SyncSessionState != nil {
		_ = a.SyncSessionState(freshMessages, a.ToolSelection, id, false)
	}
	ui.GetUI().StateMu.Lock()
	ui.GetUI().State.SessionLabel = ""
	ui.GetUI().StateMu.Unlock()
	if ch, ok := rlHistory.(interface{ Clear() }); ok {
		ch.Clear()
	}

	const clearNotice = "conversation cleared and started a new one."
	if history := ui.GetUI().GetChatHistory(); history != nil {
		history.SetNotice(clearNotice)
		ui.MarkSessionReloaded()
		return
	}
	ui.RedrawScreenWithNotice(w, a, kiReader, clearNotice)
}

func handleSessionCommand(
	a *agent.Agent,
	parts []string,
	messages *[]db.Message,
	currentSessionID *string,
	theme *style.UITheme,
	w io.Writer,
	kiReader *interceptor.KeyInterceptorReader,
	calcHistoryTokens func() (int, int, bool),
) {
	if a.Ephemeral && len(parts) > 1 {
		switch parts[1] {
		case "new", "clear":
			resetConversationState(a, kiReader)
			clearSessionWork(a, w)
			a.MessagesMu.Lock()
			*messages = nil
			a.MessagesMu.Unlock()
			*currentSessionID = ""
			a.SetActiveSessionID("")
			a.SyncSessionSystemPrompt(messages, "")
			if ui.GetUI().GetChatHistory() != nil {
				ui.MarkSessionReloaded()
			}
		default:
			fmt.Fprintln(w, "this conversation is ephemeral; persistent session operations require a saved session")
		}
		return
	}

	resetToFreshSession := func() error {
		nextID := db.NewUUID()
		store, storeErr := db.DefaultStore()
		if storeErr != nil {
			return fmt.Errorf("open session store: %w", storeErr)
		}
		previousLatest, prevErr := store.GetLatestSessionIDContext(a.Context())
		if prevErr != nil {
			return fmt.Errorf("read current latest session: %w", prevErr)
		}
		if err := store.SetLatestSessionIDContext(a.Context(), nextID); err != nil {
			return fmt.Errorf("activate new session: %w", err)
		}
		if a.SyncSessionState != nil {
			if err := a.SyncSessionState(nil, a.ToolSelection, nextID, false); err != nil {
				cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(a.Context()), 2*time.Second)
				defer cancel()
				return errors.Join(err, store.SetLatestSessionIDContext(cleanupCtx, previousLatest))
			}
		} else if err := a.SetTodos(nil); err != nil && w != nil {
			fmt.Fprintf(w, "warning: could not clear todos: %v\n", err)
		}
		resetConversationState(a, kiReader)
		*currentSessionID = nextID
		a.SetActiveSessionID(nextID)
		a.MessagesMu.Lock()
		*messages = nil
		a.MessagesMu.Unlock()
		a.SyncSessionSystemPrompt(messages, "")
		return nil
	}

	refreshSessionUI := func() {
		if ui.GetUI().GetChatHistory() != nil {
			ui.MarkSessionReloaded()
			return
		}
		syncCommandStatus(a, messages, *theme, os.Stderr, kiReader, calcHistoryTokens, true)
	}

	if len(parts) <= 1 {
		fmt.Fprintf(w, "active session: %s\n", *currentSessionID)
		fmt.Fprintln(w, "usage: /session [list | new | load [id] | branch <id> | rename <name> | clear]")
		return
	}

	switch parts[1] {
	case "list":
		sessions, err := db.GetSessionsContext(a.Context())
		if err != nil {
			fmt.Fprintf(w, "cannot list sessions: %v\n", err)
			return
		}
		if len(sessions) == 0 {
			fmt.Fprintln(w, "no past sessions found.")
			return
		}
		fmt.Fprintln(w, "past sessions:")
		for _, s := range sessions {
			activeMarker := ""
			if s.SessionID == *currentSessionID {
				activeMarker = " (active)"
			}
			previewText := style.TruncateRunes(style.SanitizeSingleLine(s.Preview), 40)
			timestamp := style.TruncateRunes(style.SanitizeSingleLine(s.Timestamp), 16)
			fmt.Fprintf(w, "  - %s [%s] (%d messages) - %s%s\n", style.SanitizeSingleLine(s.SessionID), timestamp, s.MsgCount, previewText, activeMarker)
		}

	case "new":
		if err := resetToFreshSession(); err != nil {
			fmt.Fprintf(w, "cannot create session: %v\n", err)
			return
		}
		refreshSessionUI()

	case "branch":
		if len(parts) < 3 {
			fmt.Fprintln(w, "usage: /session branch <new_session_id|entry_id>")
			return
		}
		target := parts[2]
		if currentSessionID != nil && *currentSessionID != "" {
			entries, entriesErr := db.EntriesContext(a.Context(), *currentSessionID)
			if entriesErr != nil {
				fmt.Fprintf(w, "cannot read session entries: %v\n", entriesErr)
				return
			}
			if len(entries) > 0 {
				matchedID, resolveErr := resolveEntryID(entries, target)
				if resolveErr == nil {
					handleBranchCommand(a, []string{"/branch", matchedID}, messages, currentSessionID, theme, w, kiReader)
					return
				}
				if !errors.Is(resolveErr, errEntryIDNotFound) {
					fmt.Fprintf(w, "cannot resolve entry ID: %v\n", resolveErr)
					return
				}
			}
		}
		branchID := target
		existing, err := db.LoadMessagesContext(a.Context(), branchID)
		if err != nil {
			fmt.Fprintf(w, "cannot inspect session %q: %v\n", branchID, err)
			return
		}
		if len(existing) > 0 {
			fmt.Fprintf(w, "error: session '%s' already exists.\n", branchID)
			return
		}
		a.MessagesMu.RLock()
		snapshot := slices.Clone(*messages)
		a.MessagesMu.RUnlock()
		hasContent := false
		for _, msg := range snapshot {
			if msg.HasConversationContent() {
				hasContent = true
				break
			}
		}
		if !hasContent {
			fmt.Fprintln(w, "there is no conversation to branch yet.")
			return
		}
		if err := db.RewriteSessionContext(a.Context(), branchID, snapshot); err != nil {
			fmt.Fprintf(w, "cannot branch session %q: %v\n", style.SanitizeSingleLine(branchID), err)
			return
		}
		*currentSessionID = branchID
		a.SetActiveSessionID(branchID)
		a.SyncSessionSystemPrompt(messages, "")
		if a.SyncSessionState != nil {
			_ = a.SyncSessionState(snapshot, a.ToolSelection, branchID, false)
		}
		fmt.Fprintf(w, "successfully branched session into '%s'. active session is now '%s'.\n", style.SanitizeSingleLine(branchID), style.SanitizeSingleLine(branchID))
		ui.DrawStatusBar(os.Stderr, *theme)

	case "rename":
		if len(parts) < 3 {
			fmt.Fprintln(w, "usage: /session rename <new_name>")
			return
		}
		if currentSessionID == nil || *currentSessionID == "" {
			fmt.Fprintln(w, "error: no active session to rename.")
			return
		}
		newName := strings.TrimSpace(strings.Join(parts[2:], " "))
		if newName == "" {
			fmt.Fprintln(w, "error: target session name cannot be empty.")
			return
		}
		if err := a.SetSessionName(commandContext(a, kiReader), newName); err != nil {
			fmt.Fprintf(w, "cannot rename session: %v\n", err)
			return
		}
		ui.GetUI().StateMu.Lock()
		ui.GetUI().State.SessionLabel = newName
		ui.GetUI().StateMu.Unlock()
		ui.RefreshTabTitle(os.Stderr, a)
		fmt.Fprintf(w, "session named %q.\n", newName)

	case "load":
		if len(parts) > 2 {
			selected := parts[2]
			if err := loadSavedSession(selected, currentSessionID, messages, a); err != nil {
				fmt.Fprintf(w, "cannot load session %q: %v\n", selected, err)
				return
			}
			if ui.GetUI().GetChatHistory() != nil {
				ui.MarkSessionReloaded()
			} else {
				ui.RedrawScreen(w, a, kiReader)
			}
			return
		}

		var selected string
		var startNew bool
		err := runCommandModal(kiReader, func(input io.Reader, output io.Writer) error {
			var runErr error
			selected, startNew, runErr = isession.RunSessionExplorerContext(commandContext(a, kiReader), *theme, input, output)
			return runErr
		})
		sessionChanged := false
		if err == nil {
			if startNew {
				if newErr := resetToFreshSession(); newErr != nil {
					fmt.Fprintf(w, "cannot create session: %v\n", newErr)
				} else {
					sessionChanged = true
				}
			} else if selected != "" {
				if loadErr := loadSavedSession(selected, currentSessionID, messages, a); loadErr != nil {
					fmt.Fprintf(w, "cannot load session %q: %v\n", selected, loadErr)
				} else {
					sessionChanged = true
				}
			}
		}
		if err != nil && !errors.Is(err, interactive.ErrSelectionCancelled) {
			fmt.Fprintf(w, "cannot open session picker: %v\n", err)
		}
		if sessionChanged {
			if ui.GetUI().GetChatHistory() != nil {
				ui.MarkSessionReloaded()
			} else {
				ui.RedrawScreen(w, a, kiReader)
			}
		} else {
			ui.RestoreAfterModal(w, a, kiReader)
		}

	case "clear":
		if err := db.ClearHistoryContext(a.Context()); err != nil {
			fmt.Fprintf(w, "error clearing sessions: %v\n", err)
			return
		}
		if err := resetToFreshSession(); err != nil {
			fmt.Fprintf(w, "sessions deleted, but a new session could not be activated: %v\n", err)
			return
		}
		fmt.Fprintln(w, "all conversation sessions deleted from disk.")
		refreshSessionUI()

	default:
		fmt.Fprintf(w, "active session: %s\n", *currentSessionID)
		fmt.Fprintln(w, "usage: /session [list | new | load [id] | tree | branch <id> | rename <name> | clear]")
	}
}

func handleCompressCommand(
	a *agent.Agent,
	parts []string,
	messages *[]db.Message,
	currentSessionID *string,
	theme *style.UITheme,
	w io.Writer,
	kiReader *interceptor.KeyInterceptorReader,
	calcHistoryTokens func() (int, int, bool),
) {
	sessionID := ""
	if currentSessionID != nil {
		sessionID = *currentSessionID
	}
	var focusInstructions string
	if len(parts) > 1 {
		focusInstructions = strings.TrimSpace(strings.Join(parts[1:], " "))
	}
	parent := a.Lifetime
	if kiReader != nil && kiReader.InputContext != nil {
		parent = kiReader.InputContext
	}
	if parent == nil {
		parent = a.Context()
	}
	ctx, cancel := context.WithCancel(parent)
	ui.GetUI().SetActiveCancel(cancel)
	if kiReader != nil {
		kiReader.ActiveTurn.Store(true)
	}
	var restoreTerm func()
	if fd := int(os.Stdin.Fd()); term.IsTerminal(fd) {
		restore, termErr := ui.SetNonCanonical(fd)
		if termErr != nil {
			fmt.Fprintf(w, "warning: could not set non-canonical terminal mode: %v\n", termErr)
		} else if restore != nil {
			restoreTerm = restore
		}
	}
	ui.TerminalMu.Lock()
	ui.DrawConsoleStaticControlsLocked(os.Stderr, a, kiReader, true)
	ui.TerminalMu.Unlock()

	start := time.Now()
	stopSpinner := make(chan struct{})
	spinnerDone := make(chan struct{})
	spinnerStopped := false
	stopSpinnerOnce := func() {
		if !spinnerStopped {
			spinnerStopped = true
			close(stopSpinner)
			<-spinnerDone
		}
	}
	defer func() {
		stopSpinnerOnce()
		cancel()
		ui.GetUI().WaitModalClosed()
		if restoreTerm != nil {
			restoreTerm()
		}
		ui.GetUI().SetActiveCancel(nil)
		if kiReader != nil {
			kiReader.ActiveTurn.Store(false)
		}
	}()
	go func() {
		defer close(spinnerDone)
		ticker := time.NewTicker(style.ActivitySpinnerInterval)
		defer ticker.Stop()
		frame := 0
		for {
			select {
			case <-stopSpinner:
				return
			case <-ticker.C:
				live := a.LiveSettings()
				activeTheme := style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)
				elapsed := style.FormatElapsedDuration(time.Since(start), live.ShowMicroseconds)
				label := style.NewStyle().Foreground(activeTheme.Border).Render(fmt.Sprintf("compressing (%s) · Esc to cancel", elapsed))
				ui.DrawStaticStatsLine(os.Stderr, activeTheme, style.ActivitySpinnerFrame(activeTheme, frame), label)
				frame++
			}
		}
	}()

	err := a.CompressHistory(ctx, messages, sessionID, *theme, w, focusInstructions)

	stopSpinnerOnce()
	wasCancelled := ctx.Err() != nil
	if kiReader != nil && wasCancelled {
		kiReader.ResetTypeAhead()
		cleared := kiReader.ClearQueue()
		kiReader.NotifyQueueChanged()
		if cleared > 0 {
			qStyle := style.NewStyle().Foreground(theme.TextMuted).Italic(true)
			fmt.Fprintf(w, "\n%s\n", qStyle.Render(fmt.Sprintf("[queue cleared: %d item(s)]", cleared)))
		}
		kiReader.Drain()
	}

	live := a.LiveSettings()
	*theme = style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)
	ui.DrawStaticStatsLine(os.Stderr, *theme, "", "")
	if kiReader != nil && (kiReader.ApplyPendingCollapse() || kiReader.ConsumePendingThemeRefresh()) {
		live = a.LiveSettings()
		*theme = style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)
		ui.RedrawScreen(w, a, kiReader)
	}

	if wasCancelled {
		fmt.Fprintln(w, style.NewStyle().Foreground(theme.TextMuted).Italic(true).Render("[compression cancelled]"))
		return
	}
	if err != nil {
		fmt.Fprintf(w, "cannot compact session: %v\n", err)
		return
	}
	if a.SyncSessionState != nil {
		if err := a.SyncSessionState(*messages, a.ToolSelection, sessionID, false); err != nil {
			fmt.Fprintf(w, "compacted history is active, but could not save session state: %v\n", err)
		}
	}
	pTok, cTok, estimated := calcHistoryTokens()
	statusLimit := a.GetStatusContextLimit(pTok)
	cost, costKnown := a.CalculateSessionCost(*messages)
	ui.UpdateSessionCost(cost, costKnown)
	ui.UpdateStatus(live.Model, pTok, cTok, 0, statusLimit, false, 0, ui.GetActiveTasks(a), live.ShowTokens, estimated)
	ui.DrawStatusBar(os.Stderr, *theme)
}

func applyLoadedSession(selected string, dbHistory []db.Message, currentSessionID *string, messages *[]db.Message, a *agent.Agent) error {
	store, err := db.DefaultStore()
	if err != nil {
		return err
	}
	previousLatest, err := store.GetLatestSessionIDContext(a.Context())
	if err != nil {
		return err
	}
	if err := store.SetLatestSessionIDContext(a.Context(), selected); err != nil {
		return err
	}
	if a.SyncSessionState != nil {
		if err := a.SyncSessionState(dbHistory, nil, selected, false); err != nil {
			cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(a.Context()), 2*time.Second)
			defer cancel()
			return errors.Join(err, store.SetLatestSessionIDContext(cleanupCtx, previousLatest))
		}
		if restored, ok := a.SessionMessagesSnapshot(); ok {
			dbHistory = restored
		}
	}
	resetConversationState(a, nil)
	*currentSessionID = selected
	a.SetActiveSessionID(selected)
	a.MessagesMu.Lock()
	*messages = dbHistory
	a.MessagesMu.Unlock()
	a.SyncSessionSystemPrompt(messages, selected)
	return nil
}

// Avoid passing a typed nil reader through an io.Reader interface.
func sessionInputReader(reader *interceptor.KeyInterceptorReader) io.Reader {
	if reader == nil {
		return nil
	}
	return reader
}

func loadSavedSession(selected string, currentSessionID *string, messages *[]db.Message, a *agent.Agent) error {
	history, err := a.LoadSessionMessages(selected)
	if err != nil {
		return err
	}
	for _, msg := range history {
		if msg.HasConversationContent() {
			return applyLoadedSession(selected, history, currentSessionID, messages, a)
		}
	}
	return fmt.Errorf("session not found or empty")
}
