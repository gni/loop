package agent

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"loop/pkg/agent/tool"
	bashtool "loop/pkg/agent/tool/bash"
	filetool "loop/pkg/agent/tool/file"
	"loop/pkg/config"
	"loop/pkg/db"
	"loop/pkg/domain/evidence"
	"loop/pkg/domain/limits"
	"loop/pkg/domain/message"
	"loop/pkg/ui/style"
)

type HistorySink interface {
	Append(m db.Message)
	Messages() []db.Message
}

type agentSink struct {
	a         *Agent
	messages  *[]db.Message
	sessionID string
}

func (s *agentSink) Append(m db.Message) {
	appendHistoryMessage(s.a, s.messages, s.sessionID, m)
	if s.sessionID != "" && s.a != nil {
		if err := s.a.SaveMessage(s.sessionID, m); err != nil {
			s.a.recordPersistenceError(err)
		}
	}
}

func appendHistoryMessage(a *Agent, messages *[]db.Message, id string, m db.Message) {
	if a != nil {
		a.MessagesMu.Lock()
	}
	*messages = append(*messages, m)
	if a != nil {
		a.MessagesMu.Unlock()
		a.emit(Event{Type: "message_end", SessionID: id, Message: &m})
	}
}

func (s *agentSink) Messages() []db.Message {
	if s.a != nil {
		s.a.MessagesMu.RLock()
		defer s.a.MessagesMu.RUnlock()
	}
	return message.CloneAll(*s.messages)
}

func NewAgentSink(a *Agent, messages *[]db.Message, sessionID string) HistorySink {
	return &agentSink{a: a, messages: messages, sessionID: sessionID}
}

type EnginePolicy struct {
	Config         *config.Config
	AgentName      string
	ToolAllowlist  func() []string
	AllowApproval  bool
	RunHooks       bool
	GuidedMode     bool
	BeforeToolCall func(index int, call db.ToolCall)
	ToolBatch      *ToolBatch
	SessionKey     string
	DebugPrefix    string
	ShowRecapLine  bool
	ExecContext    func() tool.AgentContext
}

type TurnAwareness struct {
	Turn          int
	MaxTurns      int
	RecapInterval int
}

func (ta *TurnAwareness) ShouldRecap() bool {
	return ta != nil && ta.RecapInterval > 0 && ta.Turn > 0 && ta.Turn%ta.RecapInterval == 0
}

func (ta *TurnAwareness) Format(who string, promptTokens, totalCompletion, effectiveLimit int) string {
	pct := 0.0
	if effectiveLimit > 0 {
		pct = float64(promptTokens) / float64(effectiveLimit) * 100.0
	}
	if ta.MaxTurns == 0 {
		return fmt.Sprintf("[recap %s] turn %d | nostop | prompt ~%d tokens | completion total ~%d tokens | effective window %d (%.1f%% used)", who, ta.Turn, promptTokens, totalCompletion, effectiveLimit, pct)
	}
	next := ta.RecapInterval - (ta.Turn % ta.RecapInterval)

	return RuntimeMessagef("recap_line", "[recap %s] turn %d/%d | prompt ~%d tokens | completion total ~%d tokens | effective window %d (%.1f%% used) | next recap in %d turn(s). Track your remaining budget before opening new work.",
		who, ta.Turn, ta.MaxTurns, promptTokens, totalCompletion, effectiveLimit, pct, next)
}

type TurnEngine struct {
	agent                      *Agent
	config                     *config.Config
	policy                     EnginePolicy
	guard                      *TurnExecutionGuard
	awareness                  *TurnAwareness
	guided                     *GuidedController
	consecutiveGuardRejections int
	compactionNoOpAt           int
	batchFailure               string
	batchFailureHard           bool
	batchDependencySkipped     bool
	batchFailures              []batchFailureEntry
}

func NewTurnEngine(a *Agent, policy EnginePolicy) *TurnEngine {
	cfg := policy.Config
	if cfg == nil && a != nil {
		a.LLMProviderMu.RLock()
		cfg = a.Config
		a.LLMProviderMu.RUnlock()
	}
	limit := a.GetLimits().ConsecutiveLimit
	thresholds := []int{3, 5}
	maxSteps := 30
	interval := 5
	guidedEnabled := policy.GuidedMode
	if cfg != nil {
		if cfg.RepeatGuardLimit > 0 {
			limit = limits.ConsecutiveLimitClamped(cfg.RepeatGuardLimit)
		}
		if len(cfg.RepeatReminderThresholds) > 0 {
			thresholds = cfg.RepeatReminderThresholds
		}
		if cfg.MaxReasoningSteps > 0 {
			maxSteps = cfg.MaxReasoningSteps
		}
		if cfg.Nostop.Enabled() && policy.AgentName == "" {
			maxSteps = 0
		}
		interval = cfg.RecapInterval
		if cfg.GuidedMode && policy.AgentName == "" {
			guidedEnabled = true
		}
	}

	guard := NewTurnExecutionGuardWithConfig(limit, thresholds)
	if a != nil {
		guard.SetObservationInvalidator(a.FileObservations)
	}

	var guidedCtrl *GuidedController
	if policy.AgentName == "" && a != nil && a.Guided != nil {
		guidedCtrl = a.Guided
		if policy.GuidedMode && !guidedCtrl.IsEnabled() {
			guidedCtrl.SetEnabled(true)
		}
	} else {
		guidedCtrl = NewGuidedController(guidedEnabled)
	}

	return &TurnEngine{
		agent:     a,
		config:    cfg,
		policy:    policy,
		guard:     guard,
		awareness: &TurnAwareness{MaxTurns: maxSteps, RecapInterval: interval},
		guided:    guidedCtrl,
	}
}

func (e *TurnEngine) SetBeforeToolCall(fn func(index int, call db.ToolCall)) {
	e.policy.BeforeToolCall = fn
}

func (e *TurnEngine) SetToolBatch(batch *ToolBatch) {
	e.policy.ToolBatch = batch
}

func (e *TurnEngine) agentLabel() string {
	if e.policy.AgentName != "" {
		return e.policy.AgentName
	}
	return "agent"
}

func (e *TurnEngine) ShouldRecap() bool {
	if e.config != nil && !e.config.Recap {
		return false
	}
	return e.awareness.ShouldRecap()
}

func (e *TurnEngine) BeginTurn() { e.awareness.Turn++ }

func (e *TurnEngine) MaybeRecap(sink HistorySink, promptTokens, totalCompletion, effectiveLimit int, w io.Writer, theme style.UITheme) string {
	if !e.ShouldRecap() {
		return ""
	}
	content := e.awareness.Format(e.agentLabel(), promptTokens, totalCompletion, effectiveLimit)
	sink.Append(db.Message{Role: "user", ContextKind: "runtime", Content: content})
	if e.policy.ShowRecapLine && e.agent != nil && e.agent.UI != nil {
		fmt.Fprintln(w, style.NewStyle().Foreground(theme.TextMuted).Italic(true).Render(content))
	}
	return content
}

func (e *TurnEngine) recordRejectedState(output string) {
	if e.agent == nil {
		return
	}
	e.agent.stateMu.Lock()
	e.agent.lastToolOutput = output
	e.agent.lastToolIsError = true
	e.agent.stateMu.Unlock()
}

func (e *TurnEngine) checkBeforeHook(tc db.ToolCall) (string, error) {
	if e.policy.RunHooks {
		if allowed, reason := e.agent.runBeforeToolHook(tc); !allowed {
			return RuntimeMessagef("hook_blocked", "Error: Tool execution blocked by before-hook: %s", reason), fmt.Errorf("blocked by hook")
		}
	}
	return "", nil
}

func (e *TurnEngine) applyAfterHook(tc db.ToolCall, output string, err error) (string, error) {
	if e.policy.RunHooks {
		return e.agent.runAfterToolHook(tc, output, err)
	}
	return output, err
}

func (e *TurnEngine) parallelExecutionAllowed() bool {
	if e.agent == nil || e.config == nil || e.agent.Registry == nil || !e.config.ParallelToolCalls || e.config.GuidedMode || e.config.Nostop.Mode == "eco" {
		return false
	}
	if e.guided != nil && e.guided.IsEnabled() {
		return false
	}
	return true
}

func (e *TurnEngine) canRunToolInParallel(tc db.ToolCall) bool {
	if !e.parallelExecutionAllowed() || e.needsInteractiveApproval(tc) {
		return false
	}
	policy := e.agent.Registry.Policy(tc.Function.Name, tc.Function.Arguments)
	if policy.ReadOnly && policy.Parallel {
		return true
	}
	return tool.NormalizeName(tc.Function.Name) == "bash" && bashtool.IsReadOnlyArguments(tc.Function.Arguments)
}

// parallelMutationTargets extracts canonical target paths for an edit or write
// call so disjoint file mutations can run concurrently without conflicting on
// the same file. Returns ok=false if the call is not a file mutation, requires
// interactive approval, or cannot be safely resolved to distinct paths.
func (e *TurnEngine) parallelMutationTargets(tc db.ToolCall) ([]string, bool) {
	if e.agent == nil || e.needsInteractiveApproval(tc) {
		return nil, false
	}
	name := tool.NormalizeName(tc.Function.Name)
	var rawPaths []string
	switch name {
	case "write":
		target, _, err := filetool.ParseWriteArguments(tc.Function.Arguments)
		if err != nil || strings.TrimSpace(target) == "" {
			return nil, false
		}
		rawPaths = []string{target}
	case "edit":
		target, edits, err := filetool.ParseEditArguments(tc.Function.Arguments)
		if err != nil || strings.TrimSpace(target) == "" {
			return nil, false
		}
		rawPaths = append(rawPaths, target)
		for _, ed := range edits {
			if strings.TrimSpace(ed.Path) != "" {
				rawPaths = append(rawPaths, ed.Path)
			}
		}
	default:
		return nil, false
	}
	resolved := make([]string, 0, len(rawPaths))
	seen := make(map[string]bool, len(rawPaths))
	for _, raw := range rawPaths {
		safe, err := e.agent.SafePath(raw)
		if err != nil || safe == "" {
			return nil, false
		}
		key := normalizeSnapshotPath(safe)
		if !seen[key] {
			seen[key] = true
			resolved = append(resolved, key)
		}
	}
	return resolved, len(resolved) > 0
}

func (e *TurnEngine) canRunStateUpdateInParallel(tc db.ToolCall) bool {
	if !e.parallelExecutionAllowed() || e.needsInteractiveApproval(tc) {
		return false
	}
	switch tool.NormalizeName(tc.Function.Name) {
	case "todo", "task_state":
		return true
	default:
		return false
	}
}

func (e *TurnEngine) canRunSubagentInParallel(tc db.ToolCall) bool {
	if !e.parallelExecutionAllowed() || e.needsInteractiveApproval(tc) {
		return false
	}
	return strings.HasPrefix(tool.NormalizeName(tc.Function.Name), "subagent__")
}

// parallelBatchEnd returns the exclusive end index for a maximal contiguous
// parallel batch starting at start. Read-only parallel tools, distinct subagent
// calls, and at most one plan/state update (such as todo, which never touches
// workspace files) batch together; disjoint-file edit/write calls batch
// together without mixing file reads and file mutations or overlapping files.
func (e *TurnEngine) parallelBatchEnd(calls []db.ToolCall, start int) int {
	if start < 0 || start >= len(calls) || !e.parallelExecutionAllowed() {
		return start + 1
	}
	if e.canRunToolInParallel(calls[start]) || e.canRunStateUpdateInParallel(calls[start]) || e.canRunSubagentInParallel(calls[start]) {
		batchBashDir := ""
		hasStateUpdate := e.canRunStateUpdateInParallel(calls[start])
		var seenSubagents map[string]bool
		if e.canRunSubagentInParallel(calls[start]) {
			seenSubagents = map[string]bool{tool.NormalizeName(calls[start].Function.Name): true}
		}
		if tool.NormalizeName(calls[start].Function.Name) == "bash" {
			batchBashDir = bashtool.ExplicitDir(calls[start].Function.Arguments)
		}
		end := start + 1
		for end < len(calls) {
			if e.canRunToolInParallel(calls[end]) {
				if tool.NormalizeName(calls[end].Function.Name) == "bash" {
					nextDir := bashtool.ExplicitDir(calls[end].Function.Arguments)
					if nextDir != "" {
						if batchBashDir != "" && batchBashDir != nextDir {
							break
						}
						batchBashDir = nextDir
					}
				}
				end++
				continue
			}
			if !hasStateUpdate && e.canRunStateUpdateInParallel(calls[end]) {
				hasStateUpdate = true
				end++
				continue
			}
			if e.canRunSubagentInParallel(calls[end]) {
				subName := tool.NormalizeName(calls[end].Function.Name)
				if seenSubagents[subName] {
					break
				}
				if seenSubagents == nil {
					seenSubagents = make(map[string]bool)
				}
				seenSubagents[subName] = true
				end++
				continue
			}
			break
		}
		return end
	}
	targets, ok := e.parallelMutationTargets(calls[start])
	if !ok {
		return start + 1
	}
	claimed := make(map[string]bool, len(targets)*2)
	for _, path := range targets {
		claimed[path] = true
	}
	end := start + 1
	for end < len(calls) {
		nextTargets, nextOK := e.parallelMutationTargets(calls[end])
		if !nextOK {
			break
		}
		conflict := false
		for _, path := range nextTargets {
			if claimed[path] {
				conflict = true
				break
			}
		}
		if conflict {
			break
		}
		for _, path := range nextTargets {
			claimed[path] = true
		}
		end++
	}
	return end
}

func (e *TurnEngine) ensureToolHeaderRendered(idx int, tc db.ToolCall, assistantContent string, isParallel bool, sr StreamRenderer, w io.Writer, theme style.UITheme, render EngineRenderer) {
	if e.policy.BeforeToolCall != nil {
		e.policy.BeforeToolCall(idx, tc)
	}
	if tc.Function.Name == "task_state" {
		if tracker, ok := sr.(ProgressCallTracker); ok {
			tracker.TrackProgressCall(idx)
		}
		return
	}
	if isParallel {
		if sr.GetToolTitleLineNumber(idx) == -1 {
			e.renderSubagentToolPrefix(w, theme)
			render.ToolHeader(w, theme, tc.Function.Name, tc.Function.Arguments)
		}
		return
	}
	if sr.GetToolTitleLineNumber(idx) == -1 {
		if e.policy.AgentName == "" && idx == 0 && strings.TrimSpace(assistantContent) != "" {
			// A deferred first tool (especially read) must not add a blank row
			// after any assistant text that was just streamed.
			if counter, ok := w.(*NewlineCounterWriter); ok {
				counter.EnsureNewline()
			} else {
				fmt.Fprint(w, "\n")
			}
		} else {
			e.renderSubagentToolPrefix(w, theme)
		}
		render.ToolHeader(w, theme, tc.Function.Name, tc.Function.Arguments)
	}
}

func executionContext(e *TurnEngine, a *Agent) tool.AgentContext {
	if e.policy.ExecContext != nil {
		if c := e.policy.ExecContext(); c != nil {
			return c
		}
	}
	return tool.AgentContext(a)
}

func (e *TurnEngine) HaltNotice() string {
	return RuntimeMessagef("halt_notice", "[%s halted: loop protection rejected %d consecutive tool calls. Stop repeating blocked actions and proceed or provide a final response.]", e.agentLabel(), e.guard.maxConsecutiveCalls)
}

func (e *TurnEngine) RecordInterruption(sink HistorySink, calls []db.ToolCall, reason string) {
	retainCtx, cancel := context.WithTimeout(context.WithoutCancel(executionContext(e, e.agent).Context()), 2*time.Second)
	defer cancel()
	for _, call := range calls {
		e.recordInterruptedCall(retainCtx, sink, call, reason, tool.ToolResult{})
	}
}

func (e *TurnEngine) recordInterruptedCall(retainCtx context.Context, sink HistorySink, call db.ToolCall, reason string, result tool.ToolResult) {
	outcome := evidence.NotExecuted
	if strings.Contains(reason, "during execution") {
		outcome = evidence.Unknown
	}
	observed := evidence.Clone(result.Evidence)
	if observed == nil {
		observed = &evidence.Record{Kind: "tool", Target: call.Function.Name, Outcome: outcome}
	} else if observed.Outcome == "" {
		observed.Outcome = outcome
	} else {
		outcome = observed.Outcome
	}
	text := RuntimeMessagef("tool_interrupted", "error: tool execution interrupted (%s)", reason)
	if observed.Changed != nil && *observed.Changed {
		text += "\nFile changes were already applied."
	}
	if observed.TaskID != "" {
		text += "\nBackground task started: " + observed.TaskID
	}
	if observed.ExitCode != nil {
		text += fmt.Sprintf("\n[Command exit code: %d]", *observed.ExitCode)
	}
	if result.Output != "" {
		text += "\n\nOutput collected before interruption:\n" + result.Output
	}
	exec := executionContext(e, e.agent)
	budget := limits.ToolOutputBytes(exec)
	text, spillPath, truncated := tool.SpillToolOutputContext(retainCtx, exec, e.policy.SessionKey, call.ID, call.Function.Name, text, budget)
	structured := result.Structured
	if truncated || len(structured) > budget {
		structured = nil
	}
	if e.policy.ToolBatch != nil {
		e.policy.ToolBatch.CancelByProviderID(call.ID)
	}
	if e.agent != nil {
		e.agent.emit(Event{Type: "tool_execution_end", SessionID: e.policy.SessionKey, ToolCall: &call, Output: text, IsError: true})
	}
	sink.Append(db.Message{Role: "tool", ToolCallID: call.ID, Name: call.Function.Name, Content: text, ToolOutcome: outcome,
		SpillPath: spillPath, ContentBlocks: result.Content, Structured: structured, Evidence: observed, TaskState: e.observeTaskTool(call, observed, true), IsError: true})
}

type EngineLoader interface {
	Pause()
	Resume()
	ShowDots()
	Feed()
	PauseDots()
}

// CompactionCooldownActive suppresses repeated automatic compaction attempts
// after a no-op compaction (e.g. summary not smaller than existing history)
// until enough new prompt tokens accumulate.
func (e *TurnEngine) CompactionCooldownActive(promptTokens, effectiveLimit int) bool {
	if e == nil || e.compactionNoOpAt <= 0 {
		return false
	}
	minimumGrowth := max(64, min(2048, effectiveLimit/8))
	return promptTokens < e.compactionNoOpAt+minimumGrowth
}

func (e *TurnEngine) NoteCompactionNoOp(promptTokens int) {
	if e != nil && promptTokens > 0 {
		e.compactionNoOpAt = promptTokens
	}
}

func (e *TurnEngine) ClearCompactionCooldown() {
	if e != nil {
		e.compactionNoOpAt = 0
	}
}

// HistoryCompacted permits rereading evidence that has left the model context,
// while retaining repeated-failure diagnostics and the operation guard.
func (e *TurnEngine) HistoryCompacted() {
	e.compactionNoOpAt = 0
	e.guard.ForgetInspectionResults()
}

func (e *TurnEngine) UserSteered() {
	previous := e.guard
	e.guard = NewTurnExecutionGuardWithConfig(previous.maxConsecutiveCalls, previous.reminderThresholds)
	e.guard.SetObservationInvalidator(previous.invalidator)
	e.consecutiveGuardRejections = 0
	e.compactionNoOpAt = 0
}
