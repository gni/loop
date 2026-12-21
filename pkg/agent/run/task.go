package run

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/gni/loop/pkg/domain/evidence"
	"github.com/gni/loop/pkg/domain/message"
	"github.com/gni/loop/pkg/domain/output"
	"github.com/gni/loop/pkg/domain/task"
	"github.com/gni/loop/pkg/domain/tool"
)

type taskKey struct{}
type taskState struct {
	mu               sync.Mutex
	state            task.State
	reminded         bool
	processMu        sync.Mutex // Serializes output snapshots and their cursors.
	processOutput    map[string]processOutputCursor
	visibleTools     map[string]bool
	discoveredTools  map[string]bool
	toolAllowlist    []string
	toolAllowlistSet bool
	progress         uint64
	seenEvidence     map[string]bool
	planTracked      bool
}

func NoteDiscoveredTool(ctx context.Context, name string) {
	state, _ := ctx.Value(taskKey{}).(*taskState)
	if state == nil {
		return
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.discoveredTools == nil {
		state.discoveredTools = make(map[string]bool)
	}
	state.discoveredTools[tool.NormalizeName(name)] = true
}

func ToolDiscovered(ctx context.Context, name string) bool {
	state, _ := ctx.Value(taskKey{}).(*taskState)
	if state == nil {
		return false
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.discoveredTools[tool.NormalizeName(name)]
}

func NoteToolAllowlist(ctx context.Context, allowlist []string) {
	state, _ := ctx.Value(taskKey{}).(*taskState)
	if state == nil {
		return
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	state.toolAllowlist = slices.Clone(allowlist)
	state.toolAllowlistSet = true
}

func ToolSearchAllowlist(ctx context.Context, fallback []string) []string {
	state, _ := ctx.Value(taskKey{}).(*taskState)
	if state == nil {
		return fallback
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.toolAllowlistSet {
		return slices.Clone(state.toolAllowlist)
	}
	return fallback
}

func NoteVisibleTools(ctx context.Context, names []string) {
	state, _ := ctx.Value(taskKey{}).(*taskState)
	if state == nil {
		return
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	state.visibleTools = make(map[string]bool, len(names))
	for _, name := range names {
		state.visibleTools[tool.NormalizeName(name)] = true
	}
}

func ToolVisible(ctx context.Context, name string) bool {
	state, _ := ctx.Value(taskKey{}).(*taskState)
	if state == nil {
		return true
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.visibleTools == nil || state.visibleTools[tool.NormalizeName(name)]
}

func reopenTask(ctx context.Context) {
	state, _ := ctx.Value(taskKey{}).(*taskState)
	if state == nil {
		return
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	state.state.Status, state.state.Source, state.state.Summary = task.Running, "runtime", ""
	state.reminded = false
}

func WithTask(ctx context.Context, id, objective string) context.Context {
	return context.WithValue(ctx, taskKey{}, &taskState{state: task.State{ID: id, Objective: objective, Status: task.Running, Source: "runtime"}})
}

func WithoutTask(ctx context.Context) context.Context {
	return context.WithValue(ctx, taskKey{}, (*taskState)(nil))
}

func TaskSnapshot(ctx context.Context) *task.State {
	syncTaskPlan(ctx)
	constraints := Instructions(ctx)
	state, _ := ctx.Value(taskKey{}).(*taskState)
	if state == nil {
		return nil
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if len(constraints) > 0 {
		state.state.Constraints = latestInstructions(append(state.state.Constraints, constraints...))
	}
	return task.Clone(&state.state)
}

func SuggestVerification(ctx context.Context, checks []evidence.Check) {
	state, _ := ctx.Value(taskKey{}).(*taskState)
	if state == nil {
		return
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	for _, check := range checks {
		found := false
		for _, current := range state.state.Verification.Checks {
			if current.Kind == check.Kind {
				found = true
				break
			}
		}
		if !found {
			state.state.Verification.Checks = append(state.state.Verification.Checks, check)
		}
	}
}

// ObserveTool records bounded executor facts. It never infers build/test success
// from command names, or promotes a successful write to task verification.
func ObserveTool(ctx context.Context, call message.ToolCall, observed *evidence.Record, failed, readOnly bool, plan []tool.TodoItem) {
	state, _ := ctx.Value(taskKey{}).(*taskState)
	if state == nil {
		return
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if !readOnly || failed || observed.HasErrors() {
		state.state.Status, state.state.Source, state.state.Summary = task.Running, "runtime", ""
	}
	if call.Function.Name == "todo" && !failed {
		state.planTracked = true
		state.state.Plan = nil
		for _, item := range plan {
			state.state.Plan = append(state.state.Plan, task.Item{ID: item.ID, Description: item.Task, Status: item.Status})
		}
	}
	entry := task.Observation{CallID: call.ID, Tool: call.Function.Name, Failed: failed, Evidence: evidence.Clone(observed)}
	if observed != nil && observed.Outcome == evidence.Succeeded && observed.Revision != "" {
		if previous := state.state.Revisions[observed.Target]; previous != "" && previous != observed.Revision {
			state.state.Verification.Invalidate(observed.Target)
			state.state.Revisions[observed.Target] = observed.Revision
		}
	}
	// An unclassified shell command can change files without reporting
	// individual revisions. Discard previous verification without claiming
	// that a mutation was observed.
	if observed != nil && observed.Kind == "command" && observed.Outcome != evidence.NotExecuted &&
		!readOnly && observed.Changed == nil && len(observed.Checks) == 0 {
		state.state.Verification.Invalidate("")
	}
	state.state.Verification.Observe(observed)
	if entry.Evidence != nil {
		entry.Evidence.Target = boundedTaskText(entry.Evidence.Target, 512)
	}
	observeLedger(state, entry)
	state.state.Observations = append(state.state.Observations, entry)
	if len(state.state.Observations) > 24 {
		state.state.Observations = append([]task.Observation(nil), state.state.Observations[len(state.state.Observations)-24:]...)
	}
}

func assessCompletion(ctx context.Context, msg *message.Message, allowReminder bool) (reminder string) {
	state, _ := ctx.Value(taskKey{}).(*taskState)
	if state == nil {
		return ""
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if !task.HasWork(&state.state) {
		return ""
	}
	pending := state.state.Pending()
	failedCheck := state.state.Verification.FailedAfterChange()
	unresolved := len(pending) > 0 || failedCheck
	if state.state.Status == task.Running || (state.state.Status == task.Completed && unresolved) {
		if allowReminder && unresolved && !state.reminded {
			state.reminded = true
			reminder = completionReminder(&state.state, pending, failedCheck)
		} else {
			if failedCheck {
				state.state.Status, state.state.Source = task.Unverified, "runtime"
				state.state.Summary = "A check failed after changes."
			} else if len(pending) > 0 {
				state.state.Status, state.state.Source = task.Unfinished, "runtime"
				state.state.Summary = "Pending plan items remain."
			} else {
				state.state.Status, state.state.Source = task.Completed, "runtime"
				state.state.Summary = ""
			}
		}
	}
	msg.TaskState = task.Clone(&state.state)
	return reminder
}

func completionReminder(state *task.State, pending []string, failedCheck bool) string {
	var parts []string
	if failedCheck {
		parts = append(parts, "A check failed after recent edits; fix and re-run it or explain why it remains failing.")
	}
	if len(pending) > 0 {
		shown := pending[:min(4, len(pending))]
		parts = append(parts, fmt.Sprintf("Pending plan items (%d): %s.", len(pending), strings.Join(shown, "; ")))
	}
	return strings.Join(parts, " ")
}

func EndTask(ctx context.Context, status Status) *task.State {
	state, _ := ctx.Value(taskKey{}).(*taskState)
	if state == nil {
		return nil
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if status == Completed && !task.HasWork(&state.state) {
		return nil
	}
	if status != Completed {
		preserveReason := state.state.Status == string(status) && state.state.Summary != ""
		state.state.Status, state.state.Source = string(status), "runtime"
		if !preserveReason {
			state.state.Summary = "Execution stopped before a final task assessment."
		}
	}
	return task.Clone(&state.state)
}

func TaskBrief(state *task.State) string {
	if state == nil {
		return ""
	}
	var parts []string
	if state.Status != "" {
		parts = append(parts, "Status: "+state.Status)
	}
	if state.Verification.Stage != "" {
		parts = append(parts, "Verification: "+state.Verification.Stage)
	}
	if pending := state.Pending(); len(pending) > 0 {
		parts = append(parts, "Pending: "+strings.Join(pending[:min(4, len(pending))], "; "))
	}
	if brief := strings.TrimSpace(ledgerBrief(state)); brief != "" {
		parts = append(parts, boundedTaskText(brief, 512))
	}
	return boundedTaskText(strings.Join(parts, "\n"), 1024)
}

func boundedTaskText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return output.UTF8Prefix(s, n) + "…"
}

type processOutputCursor struct {
	size      int
	hash      [32]byte
	version   int64
	stdout    int64
	stderr    int64
	startedAt int64
	streams   bool
}

// NewBackgroundOutput avoids resending cumulative stdout on every poll.
// The full buffer remains owned by the process and available in /task view.
func NewBackgroundOutput(ctx context.Context, id, output string, versions ...int64) string {
	state, _ := ctx.Value(taskKey{}).(*taskState)
	if state == nil {
		return output
	}
	state.processMu.Lock()
	defer state.processMu.Unlock()
	if !utf8.ValidString(output) {
		delete(state.processOutput, id)
		return output
	}
	version := int64(0)
	if len(versions) > 0 {
		version = versions[0]
	}
	previous, exists := state.processOutput[id]
	exists = exists && !previous.streams
	next := processOutputCursor{size: len(output), hash: sha256.Sum256([]byte(output)), version: version}
	state.rememberProcessOutput(id, next)
	// Identical text can still be new data after a rolling buffer fills.
	if exists && version != previous.version && next.size == previous.size && next.hash == previous.hash {
		return output
	}
	if exists && len(output) >= previous.size && sha256.Sum256([]byte(output[:previous.size])) == previous.hash {
		if len(output) == previous.size {
			return "(no new output)"
		}
		return "[New output since previous status]\n" + output[previous.size:]
	}
	return output
}
