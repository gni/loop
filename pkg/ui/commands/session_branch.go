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

func printBranchableEntries(entries []session.Record, leafPath []session.Record, w io.Writer) {
	norm := session.NormalizeEntries(entries)
	activeLeaf := ""
	if len(leafPath) > 0 {
		activeLeaf = leafPath[len(leafPath)-1].ID
	}
	var shown int
	for _, e := range norm {
		if e.ID == "" || e.Type == "session" || e.Type == "settings" || e.Type == "label" || e.Type == "prompt" {
			continue
		}
		if (e.Type == "" || e.Type == "message") && !e.Message.HasConversationContent() {
			continue
		}
		label := e.Type
		preview := ""
		switch e.Type {
		case "", "message":
			label = e.Message.Role
			preview = style.TruncateRunes(style.SanitizeSingleLine(strings.TrimSpace(e.Message.Content)), 60)
			if preview == "" && len(e.Message.ToolCalls) > 0 {
				preview = fmt.Sprintf("(%d tool call(s))", len(e.Message.ToolCalls))
			}
		case "branch":
			preview = "branch -> " + shortEntryID(e.ParentID)
		case "context", "compaction":
			preview = fmt.Sprintf("(%d message(s))", len(e.Messages))
		}
		marker := ""
		if e.ID == activeLeaf {
			marker = "  <- active"
		}
		if preview != "" {
			fmt.Fprintf(w, "  %s  %-9s %s%s\n", shortEntryID(e.ID), label, preview, marker)
		} else {
			fmt.Fprintf(w, "  %s  %-9s%s\n", shortEntryID(e.ID), label, marker)
		}
		shown++
	}
	if shown == 0 {
		fmt.Fprintln(w, "no branchable entries in this session yet.")
		return
	}
	fmt.Fprintln(w, "usage: /branch <entry_id> (or /fork <entry_id>)")
}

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

	ctx := commandContext(a, kiReader)
	entries, err := db.EntriesContext(ctx, *currentSessionID)
	if err != nil {
		fmt.Fprintf(w, "cannot inspect session entries: %v\n", err)
		return
	}

	leafPath := session.LeafPath(entries, "")
	if len(parts) < 2 {
		printBranchableEntries(entries, leafPath, w)
		return
	}

	targetArg := strings.TrimSpace(parts[1])
	targetID, err := resolveEntryID(entries, targetArg)
	if err != nil {
		fmt.Fprintf(w, "cannot resolve entry ID: %v\n", err)
		return
	}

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

	notice := fmt.Sprintf("switched active branch to entry %s (%d message(s) in context).", shortEntryID(targetID), len(projected))
	if history := ui.GetUI().GetChatHistory(); history != nil {
		history.SetNotice(notice)
		ui.MarkSessionReloaded()
	} else if kiReader != nil {
		ui.RedrawScreenWithNotice(w, a, kiReader, notice)
	} else {
		fmt.Fprintln(w, notice)
	}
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
		entries, err := db.EntriesContext(a.Context(), parentID)
		if err != nil {
			fmt.Fprintf(w, "cannot inspect session entries: %v\n", err)
			return
		}
		resolved, err := resolveEntryID(entries, parts[1])
		if err != nil {
			fmt.Fprintf(w, "cannot resolve entry ID: %v\n", err)
			return
		}
		forkEntryID = resolved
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
	notice := fmt.Sprintf("forked session from '%s'; active session is now '%s'.", parentID, newID)
	if history := ui.GetUI().GetChatHistory(); history != nil {
		history.SetNotice(notice)
		ui.MarkSessionReloaded()
	} else {
		fmt.Fprintln(w, notice)
	}
	ui.DrawStatusBar(os.Stderr, *theme)
}
