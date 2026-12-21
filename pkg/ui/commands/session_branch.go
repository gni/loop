package commands

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/domain/session"
	"github.com/gni/loop/pkg/ui"
	"github.com/gni/loop/pkg/ui/interceptor"
	"github.com/gni/loop/pkg/ui/style"
)

func shortEntryID(id string) string {
	return style.TruncateRunes(id, 8)
}

var (
	errAmbiguousEntryID = errors.New("ambiguous entry ID prefix")
	errEntryIDNotFound  = errors.New("entry ID not found")
)

func resolveEntryID(entries []session.Record, target string) (string, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return "", fmt.Errorf("empty entry ID")
	}
	for _, e := range entries {
		if e.ID == target {
			return e.ID, nil
		}
	}
	var matches []string
	for _, e := range entries {
		if strings.HasPrefix(e.ID, target) {
			matches = append(matches, e.ID)
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) > 1 {
		return "", fmt.Errorf("%w %q matches %d entries", errAmbiguousEntryID, target, len(matches))
	}
	return "", fmt.Errorf("%w: %q", errEntryIDNotFound, target)
}

func handleBranchCommand(
	a *agent.Agent,
	parts []string,
	messages *[]db.Message,
	currentSessionID *string,
	theme *style.UITheme,
	w io.Writer,
	kiReader *interceptor.KeyInterceptorReader,
) {
	if currentSessionID == nil || *currentSessionID == "" || (a != nil && a.Ephemeral) {
		fmt.Fprintln(w, "active session is ephemeral or unset; branching requires a saved session.")
		return
	}

	if len(parts) < 2 {
		fmt.Fprintln(w, "usage: /branch <entry_id>")
		return
	}

	targetArg := strings.TrimSpace(parts[1])
	ctx := commandContext(a, kiReader)
	entries, err := db.EntriesContext(ctx, *currentSessionID)
	if err != nil {
		fmt.Fprintf(w, "cannot inspect session entries: %v\n", err)
		return
	}

	targetID, err := resolveEntryID(entries, targetArg)
	if err != nil {
		fmt.Fprintf(w, "cannot resolve entry ID: %v\n", err)
		return
	}

	leafPath := session.LeafPath(entries, "")
	if len(leafPath) > 0 && leafPath[len(leafPath)-1].ID == targetID {
		fmt.Fprintf(w, "already at entry %s.\n", shortEntryID(targetID))
		return
	}

	var projected []db.Message
	if a != nil && a.SelectSessionBranch != nil {
		projected, err = a.SelectSessionBranch(ctx, targetID)
	} else {
		projected = db.ProjectMessages(session.LeafPath(entries, targetID))
		err = db.BranchContext(ctx, *currentSessionID, targetID)
	}
	if err != nil {
		fmt.Fprintf(w, "cannot branch session: %v\n", err)
		return
	}

	if a != nil {
		a.MessagesMu.Lock()
	}
	*messages = projected
	if a != nil {
		a.MessagesMu.Unlock()
	}

	if a != nil && a.SelectSessionBranch == nil {
		a.ResetSessionApproval()
		a.SyncSessionSystemPrompt(messages, "")
	}
	if kiReader != nil {
		kiReader.ResetTypeAhead()
		kiReader.ClearQueue()
		kiReader.NotifyQueueChanged()
	} else {
		ui.GetUI().StateMu.Lock()
		ui.GetUI().State.QueuedPromptsCount = 0
		ui.GetUI().StateMu.Unlock()
	}

	if history := ui.GetUI().GetChatHistory(); history != nil {
		ui.MarkSessionReloaded()
	} else if kiReader != nil {
		ui.RedrawScreen(w, a, kiReader)
	}

	fmt.Fprintf(w, "switched active branch to entry %s (%d message(s) in context).\n", shortEntryID(targetID), len(projected))
	ui.DrawStatusBar(os.Stderr, *theme)
}

func handleForkCommand(
	a *agent.Agent,
	parts []string,
	messages *[]db.Message,
	currentSessionID *string,
	theme *style.UITheme,
	w io.Writer,
) {
	if currentSessionID == nil || *currentSessionID == "" {
		fmt.Fprintln(w, "error: no active session to fork.")
		return
	}
	parentID := *currentSessionID
	forkEntryID := ""
	if len(parts) > 1 {
		forkEntryID = parts[1]
	}
	newID, err := db.ForkSessionContext(a.Context(), parentID, forkEntryID)
	if err != nil {
		fmt.Fprintf(w, "cannot fork session %s: %v\n", parentID, err)
		return
	}
	if err := loadSavedSession(newID, currentSessionID, messages, a); err != nil {
		fmt.Fprintf(w, "cannot activate forked session %s: %v\n", newID, err)
		return
	}
	fmt.Fprintf(w, "successfully forked session from '%s'. active session is now '%s'.\n", parentID, newID)
	if ui.GetUI().GetChatHistory() != nil {
		ui.MarkSessionReloaded()
	}
	ui.DrawStatusBar(os.Stderr, *theme)
}
