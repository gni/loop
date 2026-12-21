package agent

import (
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"strings"
	"time"

	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/domain/message"
	"github.com/gni/loop/pkg/ui/style"
	"slices"
)

func (a *Agent) SetActiveSessionID(sessionID string) {
	a.stateMu.Lock()
	changed := a.activeSessionID != sessionID
	if changed {
		a.sessionGeneration++
		a.sessionAutoApprove = false
		a.sessionApprovedScopes = nil
		a.sessionName, a.sessionNameKnown, a.sessionNameDirty = "", false, false
		a.pendingTaskCompletions = nil
	}
	a.activeSessionID = sessionID
	a.stateMu.Unlock()
	if changed {
		a.ensureGuided().resetPlanApproval()
	}
}

func (a *Agent) ResetSessionApproval() {
	a.stateMu.Lock()
	a.sessionAutoApprove = false
	a.sessionApprovedScopes = nil
	a.stateMu.Unlock()
	a.Guided.resetPlanApproval()
}

func (a *Agent) ActiveSessionID() string {
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	return a.activeSessionID
}

func (a *Agent) SetPendingSystemEvent(event string) {
	if a == nil || event == "" {
		return
	}
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	if a.pendingSystemEvent == "" {
		a.pendingSystemEvent = event
	} else {
		a.pendingSystemEvent += "; " + event
	}
}

func (a *Agent) TakePendingSystemEvent() string {
	if a == nil {
		return ""
	}
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	event := a.pendingSystemEvent
	a.pendingSystemEvent = ""
	return event
}

func (a *Agent) recordTaskCompletionNotice(id, status, command string) {
	if a == nil || id == "" {
		return
	}
	summary := strings.Join(strings.Fields(command), " ")
	if len([]rune(summary)) > 80 {
		summary = style.TruncateRunes(summary, 80)
	}
	line := fmt.Sprintf("- %s %s", id, status)
	if summary != "" {
		line = fmt.Sprintf("- %s %s (command: %s)", id, status, summary)
	}
	a.stateMu.Lock()
	if len(a.pendingTaskCompletions) >= 32 {
		a.pendingTaskCompletions = a.pendingTaskCompletions[1:]
	}
	a.pendingTaskCompletions = append(a.pendingTaskCompletions, line)
	a.stateMu.Unlock()
}

func (a *Agent) TakePendingTaskCompletions() []string {
	if a == nil {
		return nil
	}
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	if len(a.pendingTaskCompletions) == 0 {
		return nil
	}
	out := slices.Clone(a.pendingTaskCompletions)
	a.pendingTaskCompletions = nil
	return out
}

func (a *Agent) GetExecutionEnv() map[string]string {
	if a == nil {
		return nil
	}
	env := map[string]string{
		"LOOP_WORKSPACE": a.WorkspaceRoot,
	}
	a.stateMu.Lock()
	sessionID := a.activeSessionID
	a.stateMu.Unlock()
	if sessionID != "" {
		env["LOOP_SESSION_ID"] = sessionID
	}
	a.LLMProviderMu.RLock()
	if a.Config != nil {
		if model := a.Config.Model; model != "" {
			env["LOOP_MODEL"] = model
		}
		if provider := a.Config.ActiveProvider; provider != "" {
			env["LOOP_PROVIDER"] = provider
		}
	}
	a.LLMProviderMu.RUnlock()
	return env
}

func (a *Agent) Context() context.Context {
	a.stateMu.Lock()
	ctx := a.currentContext
	a.stateMu.Unlock()
	if ctx != nil {
		return ctx
	}
	if a.Lifetime != nil {
		return a.Lifetime
	}
	return context.Background()
}

// withLifetime lets both the caller and session shutdown stop an operation.
func (a *Agent) withLifetime(ctx context.Context) (context.Context, context.CancelFunc) {
	if a.Lifetime == nil {
		return ctx, func() {}
	}
	linked, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(a.Lifetime, cancel)
	if a.Lifetime.Err() != nil {
		cancel()
	}
	return linked, func() { stop(); cancel() }
}

func (a *Agent) CurrentWriter() io.Writer {
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	return a.currentWriter
}

func (a *Agent) CurrentTheme() style.UITheme {
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	return a.currentTheme
}

func (a *Agent) LastGenerationDuration() time.Duration {
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	return a.lastGenerationDuration
}

func (a *Agent) recordDroppedChunk() {
	if a == nil {
		return
	}
	a.stateMu.Lock()
	a.droppedChunks++
	a.lastTurnDropped++
	a.stateMu.Unlock()
}

func (a *Agent) DroppedChunks() int64 {
	if a == nil {
		return 0
	}
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	return a.droppedChunks
}

func (a *Agent) TurnDroppedChunks() int64 {
	if a == nil {
		return 0
	}
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	return a.lastTurnDropped
}

func (a *Agent) SetTurnState(w io.Writer, ctx context.Context, theme style.UITheme) {
	a.stateMu.Lock()
	a.currentWriter = w
	a.currentContext = ctx
	a.currentTheme = theme
	a.lastTurnDropped = 0
	a.stateMu.Unlock()
}

func (a *Agent) ClearTurnState() {
	a.stateMu.Lock()
	a.currentWriter = nil
	a.currentContext = nil
	a.currentTheme = style.UITheme{}
	a.stateMu.Unlock()
}

func (a *Agent) SetCurrentWriter(w io.Writer) {
	a.stateMu.Lock()
	a.currentWriter = w
	a.stateMu.Unlock()
}

func (a *Agent) SetLastGenerationDuration(d time.Duration) {
	a.stateMu.Lock()
	a.lastGenerationDuration = d
	a.stateMu.Unlock()
}

func (a *Agent) SetSuppressLiveWriter(suppressed bool) {
	a.stateMu.Lock()
	if suppressed {
		a.suppressLiveWriterDepth++
	} else if a.suppressLiveWriterDepth > 0 {
		a.suppressLiveWriterDepth--
	}
	a.stateMu.Unlock()
}

func (a *Agent) GetLiveWriter() io.Writer {
	a.stateMu.Lock()
	w := a.liveToolWriter
	suppressed := a.suppressLiveWriterDepth > 0
	a.stateMu.Unlock()
	if suppressed {
		return nil
	}
	if w != nil {
		return w
	}
	if a.LiveSettings().CollapseResults {
		return nil
	}
	return a.CurrentWriter()
}

func (a *Agent) GetChatWriter() io.Writer {
	if a == nil {
		return os.Stderr
	}
	if a.UI != nil {
		if wh, ok := a.UI.(interface{ GetPPWriter() io.Writer }); ok {
			if w := wh.GetPPWriter(); w != nil {
				return w
			}
		}
	}
	if w := a.CurrentWriter(); w != nil {
		return w
	}
	return os.Stderr
}

func (a *Agent) SetLiveBodyStreamed(streamed bool) {
	a.stateMu.Lock()
	a.liveBodyStreamed = streamed
	a.stateMu.Unlock()
}

func (a *Agent) DidStreamLiveBody() bool {
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	return a.liveBodyStreamed
}

// SetActiveParallelBatch records the call IDs currently executing concurrently
// so active-turn repaints can show all running calls collapsed in place while
// deferring later sequential batches until they begin.
func (a *Agent) SetActiveParallelBatch(callIDs []string) {
	if a == nil {
		return
	}
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	a.activeParallelCallIDs = make(map[string]bool, len(callIDs))
	for _, id := range callIDs {
		if id != "" {
			a.activeParallelCallIDs[id] = true
		}
	}
	a.liveToolResults = make(map[string]db.Message, len(callIDs))
	a.liveToolStatuses = make(map[string]string, len(callIDs))
	a.liveStatusDirty.Store(false)
}

// SetLiveToolStatus updates the in-flight status line rendered beneath a
// running tool call (such as parallel or sequential subagents).
func (a *Agent) SetLiveToolStatus(callID, status string) {
	if a == nil || callID == "" {
		return
	}
	a.stateMu.Lock()
	if a.liveToolStatuses == nil {
		a.liveToolStatuses = make(map[string]string)
	}
	if a.liveToolStatuses[callID] != status {
		a.liveToolStatuses[callID] = status
		a.liveStatusDirty.Store(true)
	}
	a.stateMu.Unlock()
}

// ClearLiveToolStatus removes the in-flight status line for callID.
func (a *Agent) ClearLiveToolStatus(callID string) {
	if a == nil || callID == "" {
		return
	}
	a.stateMu.Lock()
	if len(a.liveToolStatuses) > 0 {
		delete(a.liveToolStatuses, callID)
		a.liveStatusDirty.Store(true)
	}
	a.stateMu.Unlock()
}

// ConsumeLiveStatusDirty reports whether any in-flight tool status changed since
// the previous active-turn repaint and clears the dirty flag.
func (a *Agent) ConsumeLiveStatusDirty() bool {
	if a == nil {
		return false
	}
	return a.liveStatusDirty.Swap(false)
}

// SetLiveToolResult publishes a completed parallel tool result for immediate
// UI rendering under its own header before model-order persistence finishes.
func (a *Agent) SetLiveToolResult(msg db.Message) {
	if a == nil || msg.ToolCallID == "" {
		return
	}
	a.stateMu.Lock()
	if a.liveToolResults == nil {
		a.liveToolResults = make(map[string]db.Message)
	}
	a.liveToolResults[msg.ToolCallID] = message.Clone(msg)
	if len(a.liveToolStatuses) > 0 {
		delete(a.liveToolStatuses, msg.ToolCallID)
	}
	a.stateMu.Unlock()
}

// ClearLiveParallelBatch clears temporary parallel batch presentation state.
func (a *Agent) ClearLiveParallelBatch() {
	if a == nil {
		return
	}
	a.stateMu.Lock()
	a.activeParallelCallIDs = nil
	a.liveToolResults = nil
	a.liveToolStatuses = nil
	a.liveStatusDirty.Store(false)
	a.stateMu.Unlock()
}

// LiveParallelState returns a thread-safe snapshot of in-flight parallel batch
// call IDs, completed results ahead of model-order persistence, and live status
// lines for active calls.
func (a *Agent) LiveParallelState() (results []db.Message, activeIDs map[string]bool, statuses map[string]string) {
	if a == nil {
		return nil, nil, nil
	}
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	if len(a.liveToolResults) > 0 {
		results = make([]db.Message, 0, len(a.liveToolResults))
		for _, msg := range a.liveToolResults {
			results = append(results, message.Clone(msg))
		}
	}
	if len(a.activeParallelCallIDs) > 0 {
		activeIDs = make(map[string]bool, len(a.activeParallelCallIDs))
		maps.Copy(activeIDs, a.activeParallelCallIDs)
	}
	if len(a.liveToolStatuses) > 0 {
		statuses = make(map[string]string, len(a.liveToolStatuses))
		maps.Copy(statuses, a.liveToolStatuses)
	}
	return results, activeIDs, statuses
}
