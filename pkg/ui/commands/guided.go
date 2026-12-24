package commands

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/domain/message"
	"github.com/gni/loop/pkg/ui"
	"github.com/gni/loop/pkg/ui/interceptor"
	"github.com/gni/loop/pkg/ui/style"
)

func handleGuidedCommand(
	a *agent.Agent,
	parts []string,
	theme *style.UITheme,
	w io.Writer,
	kiReader *interceptor.KeyInterceptorReader,
) {
	if a == nil {
		return
	}

	sub := "toggle"
	if len(parts) > 1 {
		sub = strings.ToLower(strings.TrimSpace(parts[1]))
	}

	switch sub {
	case "toggle", "on", "enable", "true", "1", "off", "disable", "false", "0":
		if err := a.UpdateLiveSettings(func(next *agent.LiveSettings) {
			switch sub {
			case "toggle":
				next.GuidedMode = !next.GuidedMode
			case "on", "enable", "true", "1":
				next.GuidedMode = true
			default:
				next.GuidedMode = false
			}
		}); err != nil {
			fmt.Fprintln(w, err)
			return
		}
	case "approve":
		todos := a.GetTodos()
		if len(todos) == 0 {
			fmt.Fprintln(w, "no active todo plan to approve.")
			return
		}
		a.Guided.ApprovePlan(todos)
		fmt.Fprintf(w, "approved plan (%d step(s)).\n", len(todos))
		return
	case "plan", "status":
		fmt.Fprintf(w, "guided mode: %v (phase: %s, approved: %v)\n",
			a.IsGuidedMode(), a.Guided.Phase(), a.Guided.IsPlanApproved())
		for i, item := range a.GetTodos() {
			fmt.Fprintf(w, "  %d. [%s] %s\n", i+1, item.Status, item.Task)
		}
		return
	default:
		fmt.Fprintln(w, "usage: /guided [on | off | status | plan | approve]")
		return
	}

	if a.ConfigPath != "" {
		saveConfigUpdate(a, w)
	}
	stateStr := "disabled"
	if a.IsGuidedMode() {
		stateStr = "enabled"
	}
	fmt.Fprintf(w, "guided mode %s.\n", stateStr)
	live := a.LiveSettings()
	ui.DrawStaticPromptSeparator(os.Stderr, live.ShowThinking, live.ReasoningEffort, *theme)
	ui.DrawStatusBar(os.Stderr, *theme)
	if kiReader != nil {
		ui.RefreshConsoleAfterTurn(os.Stderr, a, kiReader)
	}
}

func handleAutoCommand(
	a *agent.Agent,
	parts []string,
	theme *style.UITheme,
	w io.Writer,
	kiReader *interceptor.KeyInterceptorReader,
) {
	if a == nil {
		return
	}
	var enabled bool
	hasArg := len(parts) > 1
	if hasArg {
		var err error
		enabled, err = config.ParseBoolValue(parts[1])
		if err != nil {
			fmt.Fprintln(w, "usage: /auto [on | off]")
			return
		}
	}
	if err := a.UpdateLiveSettings(func(next *agent.LiveSettings) {
		if !hasArg {
			enabled = !next.AutoApprove
		}
		next.AutoApprove = enabled
	}); err != nil {
		fmt.Fprintln(w, err)
		return
	}
	if a.ConfigPath != "" {
		saveConfigUpdate(a, w)
	}
	stateStr := "disabled"
	if enabled {
		stateStr = "enabled"
	}
	fmt.Fprintf(w, "auto-approve %s.\n", stateStr)
	live := a.LiveSettings()
	ui.DrawStaticPromptSeparator(os.Stderr, live.ShowThinking, live.ReasoningEffort, *theme)
	ui.DrawStatusBar(os.Stderr, *theme)
	if kiReader != nil {
		ui.RefreshConsoleAfterTurn(os.Stderr, a, kiReader)
	}
}

func handleUndoCommand(
	a *agent.Agent,
	messages *[]db.Message,
	currentSessionID *string,
	theme *style.UITheme,
	w io.Writer,
	kiReader *interceptor.KeyInterceptorReader,
) {
	if a == nil || messages == nil {
		fmt.Fprintln(w, "nothing to undo: conversation history is empty.")
		return
	}

	a.MessagesMu.RLock()
	snapshot := message.CloneAll(*messages)
	a.MessagesMu.RUnlock()
	lastUserIdx := -1
	for i := len(snapshot) - 1; i >= 0; i-- {
		if snapshot[i].IsUserInput() {
			lastUserIdx = i
			break
		}
	}

	if lastUserIdx < 0 {
		fmt.Fprintln(w, "nothing to undo: no user turn found in history.")
		return
	}

	userMsg := snapshot[lastUserIdx]
	userPreview := strings.TrimSpace(userMsg.Content)
	if runes := []rune(userPreview); len(runes) > 60 {
		userPreview = string(runes[:60]) + "..."
	}

	remaining := snapshot[:lastUserIdx:lastUserIdx]
	id := ""
	if currentSessionID != nil {
		id = *currentSessionID
	}
	if err := a.RewriteSession(a.Context(), id, remaining); err != nil {
		fmt.Fprintf(w, "could not undo turn: %v\n", err)
		return
	}
	removedCount := len(snapshot) - lastUserIdx
	a.MessagesMu.Lock()
	*messages = remaining
	a.MessagesMu.Unlock()

	a.ResetSessionApproval()
	if kiReader != nil {
		kiReader.ResetTypeAhead()
		kiReader.ClearQueue()
		kiReader.NotifyQueueChanged()
	}
	a.SyncSessionSystemPrompt(messages, "")
	if a.SyncSessionState != nil {
		if err := a.SyncSessionState(remaining, a.ToolSelection, id, false); err != nil {
			fmt.Fprintf(w, "turn removed, but could not sync runtime state: %v\n", err)
		}
	}

	notice := fmt.Sprintf("undid last turn: %q (%d message(s) removed, %d remaining).", userPreview, removedCount, len(*messages))
	if a.TurnBackupCount() > 0 {
		notice += " (file backups remain; run /rollback list to inspect or switch backups)"
	}

	if history := ui.GetUI().GetChatHistory(); history != nil {
		history.SetNotice(notice)
		ui.MarkSessionReloaded()
		return
	}
	if kiReader != nil {
		ui.RedrawScreenWithNotice(w, a, kiReader, notice)
		return
	}
	fmt.Fprintln(w, notice)
}
