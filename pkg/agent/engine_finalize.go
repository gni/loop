package agent

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"sort"
	"strings"

	"loop/pkg/agent/tool"
	filetool "loop/pkg/agent/tool/file"
	"loop/pkg/db"
	"loop/pkg/domain/evidence"
	"loop/pkg/domain/limits"
	"loop/pkg/domain/task"
	"loop/pkg/ui/style"
)

// Progress calls have no heading, but rejected and unpreviewed results still
// need a semantic replay entry before their output is recorded.
func recordRenderedToolResult(sr StreamRenderer, index int, call db.ToolCall, output string, failed bool, stats *evidence.LineChanges) {
	if call.Function.Name == "task_state" {
		if tracker, ok := sr.(ProgressCallTracker); ok {
			tracker.TrackProgressCall(index)
		}
	}
	if recorder, ok := sr.(ToolResultRecorder); ok {
		recorder.RecordToolResult(index, call.Function.Arguments, output, failed)
	}
	if stats != nil {
		if statsRecorder, ok := sr.(ToolResultLineChangesRecorder); ok {
			statsRecorder.RecordToolLineChanges(index, stats)
		}
	}
}

type batchFailureEntry struct {
	index      int
	label      string
	syntaxOnly bool
}

func batchFailureLabel(tc db.ToolCall) string {
	name := tool.NormalizeName(tc.Function.Name)
	if name == "" {
		name = tc.Function.Name
	}
	target := ""
	switch name {
	case "read", "edit", "write", "delete", "list_directory", "grep", "find_files":
		target = strings.TrimSpace(filetool.ExtractFilePath(tc.Function.Arguments))
	case "bash":
		var args struct {
			Command string `json:"command"`
			Cmd     string `json:"cmd"`
		}
		if tool.ParseToolArguments(tc.Function.Arguments, &args, func(s string) { args.Command = s }) == nil {
			raw := strings.TrimSpace(args.Command)
			if raw == "" {
				raw = strings.TrimSpace(args.Cmd)
			}
			target = strings.Join(strings.Fields(raw), " ")
		}
	}
	if target == "" {
		return name
	}
	const maxTarget = 48
	if style.CellWidth(target) > maxTarget {
		target = style.TruncateCells(target, maxTarget-1) + "…"
	}
	return fmt.Sprintf("%s (%s)", name, target)
}

func (e *TurnEngine) recordBatchFailure(idx int, tc db.ToolCall, syntaxOnly bool) {
	e.batchFailures = append(e.batchFailures, batchFailureEntry{
		index:      idx,
		label:      batchFailureLabel(tc),
		syntaxOnly: syntaxOnly,
	})
}

func (e *TurnEngine) formatBatchFailureReminder(totalCalls int) string {
	if totalCalls <= 1 || len(e.batchFailures) == 0 {
		return ""
	}
	entries := append([]batchFailureEntry(nil), e.batchFailures...)
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].index < entries[j].index
	})
	dedup := entries[:0]
	for _, entry := range entries {
		if len(dedup) > 0 && dedup[len(dedup)-1].index == entry.index {
			continue
		}
		dedup = append(dedup, entry)
	}
	// If the only failure was the final call in the batch, its error is already
	// the last message in context and needs no extra reminder.
	if len(dedup) == 0 || dedup[0].index >= totalCalls-1 {
		return ""
	}
	labels := make([]string, len(dedup))
	allSyntax := true
	for i, entry := range dedup {
		labels[i] = entry.label
		if !entry.syntaxOnly {
			allSyntax = false
		}
	}
	noun := "Earlier tool"
	if len(dedup) > 1 {
		noun = "Earlier tools"
	}
	if allSyntax {
		return fmt.Sprintf("[Batch failure reminder] %s in this batch reported syntax errors while remaining calls continued: %s. Review the diagnostics above and fix them before continuing.", noun, strings.Join(labels, ", "))
	}
	if len(dedup) > 1 {
		return fmt.Sprintf("[Batch failure reminder] %s in this batch failed while remaining calls continued: %s. Review the error results above and address them before continuing if needed.", noun, strings.Join(labels, ", "))
	}
	return fmt.Sprintf("[Batch failure reminder] %s in this batch failed while remaining calls continued: %s. Review the error result above and address it before continuing if needed.", noun, strings.Join(labels, ", "))
}

func isBatchNonBlockingTool(name string) bool {
	switch tool.NormalizeName(name) {
	case "todo", "task_state":
		return true
	default:
		return false
	}
}

func bypassesParallelIOSem(name string) bool {
	norm := tool.NormalizeName(name)
	return norm == "todo" || norm == "task_state" || norm == "get_task_status" || strings.HasPrefix(norm, "subagent__")
}

func (e *TurnEngine) prepareDuplicateToolResult(idx int, tc db.ToolCall, output string, sr StreamRenderer) db.Message {
	if e.policy.ToolBatch != nil {
		e.policy.ToolBatch.SetResult(idx, output, nil)
		e.policy.ToolBatch.Finish(idx, false)
	}
	recordRenderedToolResult(sr, idx, tc, output, false, nil)
	e.agent.emit(Event{Type: "tool_execution_end", SessionID: e.policy.SessionKey, ToolCall: &tc, Output: output, IsError: false})
	observed := &evidence.Record{Kind: "tool", Target: tc.Function.Name, Outcome: evidence.NotExecuted}
	return db.Message{Role: "tool", ToolCallID: tc.ID, Name: tc.Function.Name, Content: output, IsError: false, ToolOutcome: evidence.NotExecuted, Evidence: observed, TaskState: e.observeTaskTool(tc, observed, false)}
}

func (e *TurnEngine) emitDuplicateToolCall(
	idx int,
	tc db.ToolCall,
	output string,
	sink HistorySink,
	sr StreamRenderer,
	w io.Writer,
	theme style.UITheme,
	render EngineRenderer,
) {
	msg := e.prepareDuplicateToolResult(idx, tc, output, sr)
	sr.CompleteToolCall(idx, tc.Function.Name, tc.Function.Arguments, false)
	render.ToolOutput(w, theme, output, false, tc.Function.Name, tc.Function.Arguments, false)
	sink.Append(msg)
}

func (e *TurnEngine) prepareRejectedToolResult(idx int, tc db.ToolCall, output string, dependencySkipped bool, sr StreamRenderer) db.Message {
	if !dependencySkipped {
		e.guard.RecordPostExecution(tc.Function.Name, tc.Function.Arguments, output, fmt.Errorf("tool rejected: %s", output))
		e.recordRejectedState(output)
		e.recordBatchFailure(idx, tc, false)
		if !isBatchNonBlockingTool(tc.Function.Name) {
			if e.batchFailure == "" {
				e.batchFailure = tc.Function.Name
			}
			e.batchFailureHard = true
		}
	}
	if e.policy.ToolBatch != nil {
		e.policy.ToolBatch.SetResult(idx, output, fmt.Errorf("tool rejected"))
		e.policy.ToolBatch.Finish(idx, true)
	}
	recordRenderedToolResult(sr, idx, tc, output, true, nil)
	e.agent.emit(Event{Type: "tool_execution_end", SessionID: e.policy.SessionKey, ToolCall: &tc, Output: output, IsError: true})
	observed := &evidence.Record{Kind: "tool", Target: tc.Function.Name, Outcome: evidence.NotExecuted}
	return db.Message{Role: "tool", ToolCallID: tc.ID, Name: tc.Function.Name, Content: output, IsError: true, ToolOutcome: evidence.NotExecuted, Evidence: observed, TaskState: e.observeTaskTool(tc, observed, true)}
}

func (e *TurnEngine) emitRejectedToolCall(
	idx int,
	tc db.ToolCall,
	output string,
	completeHeader bool,
	bodyStreamed bool,
	sink HistorySink,
	sr StreamRenderer,
	w io.Writer,
	theme style.UITheme,
	render EngineRenderer,
	dependencySkipped bool,
) {
	msg := e.prepareRejectedToolResult(idx, tc, output, dependencySkipped, sr)
	if (tc.Function.Name == "write" || tc.Function.Name == "edit") && bodyStreamed {
		if replacer, ok := sr.(WriteResultPresenter); ok {
			label := "⎿  Not saved (details below)"
			if tc.Function.Name == "edit" {
				label = "⎿  Not applied (details below)"
			}
			_ = replacer.TryCompleteWriteResult(idx, label)
		}
	}
	if completeHeader {
		sr.CompleteToolCall(idx, tc.Function.Name, tc.Function.Arguments, true)
	}
	render.ToolOutput(w, theme, output, true, tc.Function.Name, tc.Function.Arguments, bodyStreamed)
	sink.Append(msg)
}

func (e *TurnEngine) prepareFinalizedToolResult(
	idx int,
	tc db.ToolCall,
	rawOutput string,
	toolErr error,
	preserveEditOutput bool,
	sr StreamRenderer,
	rich tool.ToolResult,
) (db.Message, string) {
	a := e.agent
	if toolErr != nil || rich.Evidence.HasErrors() {
		e.recordBatchFailure(idx, tc, toolErr == nil && rich.Evidence.HasErrors())
		if !isBatchNonBlockingTool(tc.Function.Name) {
			if e.batchFailure == "" {
				e.batchFailure = tc.Function.Name
			}
			if tool.NormalizeName(tc.Function.Name) != "bash" {
				e.batchFailureHard = true
			}
		}
	}
	if rich.Evidence == nil {
		outcome := evidence.Succeeded
		if toolErr != nil {
			outcome = evidence.Failed
		}
		if isRepetitionError(toolErr) {
			outcome = evidence.NotExecuted
		}
		rich.Evidence = &evidence.Record{Kind: "tool", Target: tc.Function.Name, Outcome: outcome}
	}
	if rich.Evidence.ExitCode != nil {
		rawOutput = strings.TrimRight(rawOutput, "\r\n") + fmt.Sprintf("\n\n[Command exit code: %d]", *rich.Evidence.ExitCode)
		rawOutput = strings.TrimLeft(rawOutput, "\n")
	}
	rich.Evidence.Digest = fmt.Sprintf("%x", sha256.Sum256([]byte(rawOutput)))
	if !isRepetitionError(toolErr) {
		e.guard.RecordObservedResult(tc.Function.Name, tc.Function.Arguments, rawOutput, toolErr, rich.Evidence)
		if reminder := e.guard.GetAdvisoryReminder(tc.Function.Name, tc.Function.Arguments); reminder != "" {
			if tc.Function.Name == "task_state" && toolErr == nil {
				rawOutput = task.AddProgressAdvisory(rawOutput, reminder)
			} else {
				rawOutput += "\n\n[" + reminder + "]"
			}
		}
	}
	recovery := tool.RecoveryFor(tc.Function.Name, tc.Function.Arguments, toolErr)
	if recovery != nil && recovery.Tool != "" {
		allowed := false
		if e.agent.Registry != nil {
			_, available := e.agent.Registry.Lookup(recovery.Tool)
			allowed = available && !e.agent.Registry.IsDisabled(recovery.Tool)
		}
		if e.policy.ToolAllowlist != nil {
			allowed = allowed && tool.IsAllowedTool(recovery.Tool, e.policy.ToolAllowlist())
		}
		if !allowed {
			recovery.Tool, recovery.Arguments = "", nil
		}
	}
	if toolErr != nil {
		rawOutput = FormatToolExecutionFailure(tc.Function.Name, rawOutput, toolErr, recovery)
	}
	if rawOutput == "" {
		rawOutput = "(no output)"
	}

	exec := executionContext(e, a)
	budget := limits.ToolOutputBytes(exec)
	if !rich.Evidence.HasErrors() {
		for _, check := range rich.Evidence.Checks {
			if check.Kind != "syntax" && check.Status == evidence.Passed {
				budget = min(budget, 1024)
			}
		}
	}
	skillName := ""
	if toolErr == nil && tc.Function.Name == "load_skill" {
		skillName, _ = tool.ParseSkillName(tc.Function.Arguments)
	}
	// Selected skill instructions are context, not a command log preview.
	// The request budget still enforces the model's overall context limit.
	pruned, spillPath, truncated := rawOutput, "", false
	if skillName == "" {
		pruned, spillPath, truncated = tool.SpillToolOutput(exec, e.policy.SessionKey, tc.ID, tc.Function.Name, rawOutput, budget)
	}
	if tc.Function.Name == "read" && rich.Output != "" && !strings.Contains(pruned, rich.Output) {
		if observer, ok := exec.(interface{ InvalidateReadCoverage(string) }); ok {
			observer.InvalidateReadCoverage(rich.Evidence.Target)
		}
	}
	structured := rich.Structured
	if truncated || len(structured) > budget {
		structured = nil
	}
	var metrics any
	if a.EventSink != nil {
		metrics = map[string]any{"duration_ms": rich.Evidence.DurationMS, "repeat_count": e.guard.ConsecutiveIdenticalCount(), "checks": rich.Evidence.Checks}
	}
	a.emit(Event{Type: "tool_execution_end", SessionID: e.policy.SessionKey, ToolCall: &tc, Output: pruned, IsError: toolErr != nil, Data: metrics})
	if e.policy.ToolBatch != nil {
		e.policy.ToolBatch.SetResult(idx, pruned, toolErr)
		e.policy.ToolBatch.Finish(idx, toolErr != nil)
	}

	recordRenderedToolResult(sr, idx, tc, pruned, toolErr != nil, rich.Evidence.LineChanges)

	a.stateMu.Lock()
	if !preserveEditOutput || !IsInspectionTool(tc.Function.Name) || !a.lastToolWasEdit || a.lastToolOutput == "" {
		a.lastToolOutput = pruned
		a.lastToolIsError = toolErr != nil
		a.lastToolWasEdit = tc.Function.Name == "edit"
	}
	a.stateMu.Unlock()

	msg := db.Message{
		Role:          "tool",
		ToolCallID:    tc.ID,
		Name:          tc.Function.Name,
		Content:       pruned,
		SkillName:     skillName,
		SpillPath:     spillPath,
		ContentBlocks: rich.Content,
		Structured:    structured,
		Recovery:      recovery,
		Evidence:      evidence.Clone(rich.Evidence),
		IsError:       toolErr != nil,
		TaskState:     e.observeTaskTool(tc, rich.Evidence, toolErr != nil),
	}
	return msg, pruned
}

func (e *TurnEngine) finalizeToolCall(
	idx int,
	tc db.ToolCall,
	rawOutput string,
	toolErr error,
	approvalRendered bool,
	preserveEditOutput bool,
	sink HistorySink,
	sr StreamRenderer,
	w io.Writer,
	theme style.UITheme,
	render EngineRenderer,
	afterCall func(tc db.ToolCall, output string, toolErr error),
	rich tool.ToolResult,
) {
	a := e.agent
	msg, pruned := e.prepareFinalizedToolResult(idx, tc, rawOutput, toolErr, preserveEditOutput, sr, rich)

	isSubagentCall := strings.HasPrefix(tc.Function.Name, "subagent__")
	if !isSubagentCall && !approvalRendered {
		sr.CompleteToolCall(idx, tc.Function.Name, tc.Function.Arguments, toolErr != nil)
	}
	if !isSubagentCall {
		var lineChanges *evidence.LineChanges
		if msg.Evidence != nil {
			lineChanges = msg.Evidence.LineChanges
		}
		livePreviewed := sr.DidStreamToolBody(idx)
		hasPendingRow := false
		if pending, ok := sr.(interface{ HasPendingWriteResult(int) bool }); ok {
			hasPendingRow = pending.HasPendingWriteResult(idx)
		}
		bodyStreamed := livePreviewed || (preserveEditOutput && a.DidStreamLiveBody())
		// The proposed edit was streamed as +/- lines. Render the verified
		// one-line result beside that preview, not a duplicate full diff.
		// On terminal resize, history intentionally shows the authoritative
		// diff instead of the provisional argument preview.
		if tc.Function.Name == "edit" {
			bodyStreamed = false
		}
		resultHandled := false
		if (livePreviewed || hasPendingRow) && (tc.Function.Name == "write" || tc.Function.Name == "edit") {
			if toolErr != nil {
				if replacer, ok := sr.(WriteResultPresenter); ok {
					_ = replacer.TryCompleteWriteResult(idx, "⎿  Error (details below)")
				}
			} else {
				var rendered bytes.Buffer
				renderToolOutput(render, &rendered, theme, pruned, false, tc.Function.Name, tc.Function.Arguments, tc.Function.Name == "write", lineChanges)
				editDiffAlreadyShown := true
				if tc.Function.Name == "edit" {
					if ep, ok := sr.(EditPreviewPresenter); ok {
						editDiffAlreadyShown = ep.HasRenderedEditDiff(idx)
					}
				}
				if tc.Function.Name == "edit" && !editDiffAlreadyShown && !a.LiveSettings().CollapseResults {
					if ep, ok := sr.(EditPreviewPresenter); ok && ep.ReplaceCompactEditOutput(idx, rendered.String()) {
						resultHandled = true
					} else if replacer, ok := sr.(WriteResultPresenter); ok {
						// Compact row could not be expanded in place; clear the
						// receiving placeholder and let ToolOutput render the full diff.
						_ = replacer.TryCompleteWriteResult(idx, "⎿  Applied (diff below)")
					}
				} else if !resultHandled {
					if line := verifiedToolSummaryLine(rendered.String()); line != "" {
						if replacer, ok := sr.(WriteResultPresenter); ok {
							_ = replacer.TryCompleteWriteResult(idx, line)
						}
						// Old previews may have scrolled away; their result must
						// not appear beneath an unrelated later file.
						resultHandled = true
					}
				}
			}
		}
		if !resultHandled {
			renderToolOutput(render, w, theme, pruned, toolErr != nil, tc.Function.Name, tc.Function.Arguments, bodyStreamed, lineChanges)
		}
	}

	sink.Append(msg)
	if afterCall != nil {
		afterCall(tc, pruned, toolErr)
	}
}

// verifiedToolSummaryLine extracts the final ⎿ summary from normal tool
// rendering. It must never return an unverified preview or a multiline diff.
func verifiedToolSummaryLine(rendered string) string {
	lines := strings.Split(strings.TrimRight(rendered, "\r\n"), "\n")
	if len(lines) == 0 {
		return ""
	}
	line := lines[len(lines)-1]
	if strings.HasPrefix(strings.TrimSpace(style.StripAnsi(line)), "⎿") {
		return line
	}
	return ""
}

func (e *TurnEngine) emitHaltNotice(sink HistorySink, w io.Writer, theme style.UITheme) {
	haltNotice := e.HaltNotice()
	sink.Append(db.Message{Role: "assistant", Content: haltNotice})
	if e.agent != nil && e.agent.UI != nil {
		fmt.Fprintln(w, style.NewStyle().Foreground(theme.Error).Bold(true).Render(haltNotice))
	} else {
		fmt.Fprintln(w, haltNotice)
	}
}
