package agent

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"strings"

	"github.com/gni/loop/pkg/agent/tool"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/domain/evidence"
	"github.com/gni/loop/pkg/domain/limits"
	domaintool "github.com/gni/loop/pkg/domain/tool"
	"github.com/gni/loop/pkg/ui/style"
)

func recordRenderedToolResult(sr StreamRenderer, index int, call db.ToolCall, output string, failed bool, stats *evidence.LineChanges) {
	if recorder, ok := sr.(ToolResultRecorder); ok {
		recorder.RecordToolResult(index, call.Function.Arguments, output, failed)
	}
	if stats != nil {
		if statsRecorder, ok := sr.(ToolResultLineChangesRecorder); ok {
			statsRecorder.RecordToolLineChanges(index, stats)
		}
	}
}

func isBatchNonBlockingTool(name string) bool {
	switch domaintool.NormalizeName(name) {
	case "todo":
		return true
	default:
		return false
	}
}

func bypassesParallelIOSem(name string) bool {
	norm := domaintool.NormalizeName(name)
	return norm == "todo" || norm == "get_task_status" || norm == "subagent" || norm == "inspect_subagent"
}

func executeToolCallPrepared(ctx tool.AgentContext, executor tool.ToolExecutor, tc db.ToolCall) (tool.ToolResult, error) {
	if tc.ID != "" {
		if aware, ok := executor.(callAwareToolExecutor); ok {
			return aware.ExecuteForCall(ctx, tc.ID, tc.Function.Arguments)
		}
	}
	return tool.ExecutePreparedResult(ctx, executor, tc.Function.Arguments)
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
	tcx turnCallContext,
	idx int,
	tc db.ToolCall,
	output string,
) {
	msg := e.prepareDuplicateToolResult(idx, tc, output, tcx.sr)
	tcx.sr.CompleteToolCall(idx, tc.Function.Name, tc.Function.Arguments, false)
	tcx.render.ToolOutput(tcx.w, tcx.theme, output, false, tc.Function.Name, tc.Function.Arguments, false)
	tcx.sink.Append(msg)
}

func (e *TurnEngine) prepareRejectedToolResult(idx int, tc db.ToolCall, output string, dependencySkipped bool, sr StreamRenderer) db.Message {
	if !dependencySkipped {
		e.guard.RecordPostExecution(tc.Function.Name, tc.Function.Arguments, output, fmt.Errorf("tool rejected: %s", output))
		e.recordRejectedState(output)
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
	tcx turnCallContext,
	idx int,
	tc db.ToolCall,
	output string,
	completeHeader bool,
	bodyStreamed bool,
	dependencySkipped bool,
) {
	msg := e.prepareRejectedToolResult(idx, tc, output, dependencySkipped, tcx.sr)
	normName := domaintool.NormalizeName(tc.Function.Name)
	if (normName == "write" || normName == "edit") && bodyStreamed {
		if replacer, ok := tcx.sr.(WriteResultPresenter); ok {
			label := "└  Not saved (details below)"
			if normName == "edit" {
				label = "└  Not applied (details below)"
			}
			_ = replacer.TryCompleteWriteResult(idx, label)
		}
	}
	if completeHeader {
		tcx.sr.CompleteToolCall(idx, tc.Function.Name, tc.Function.Arguments, true)
	}
	tcx.render.ToolOutput(tcx.w, tcx.theme, output, true, tc.Function.Name, tc.Function.Arguments, bodyStreamed)
	tcx.sink.Append(msg)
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
		if !isBatchNonBlockingTool(tc.Function.Name) {
			if e.batchFailure == "" {
				e.batchFailure = tc.Function.Name
			}
			if domaintool.NormalizeName(tc.Function.Name) != "bash" {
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
	if a.eventSink() != nil {
		metrics = map[string]any{"duration_ms": rich.Evidence.DurationMS, "repeat_count": e.guard.ConsecutiveIdenticalCount(), "checks": rich.Evidence.Checks}
	}
	a.emit(Event{Type: "tool_execution_end", SessionID: e.policy.SessionKey, ToolCall: &tc, Output: pruned, IsError: toolErr != nil, Data: metrics})
	if e.policy.ToolBatch != nil {
		e.policy.ToolBatch.SetResult(idx, pruned, toolErr)
		e.policy.ToolBatch.Finish(idx, toolErr != nil)
	}

	recordRenderedToolResult(sr, idx, tc, pruned, toolErr != nil, rich.Evidence.LineChanges)

	a.stateMu.Lock()
	if !preserveEditOutput || !tool.PolicyForName(tc.Function.Name, "").ReadOnly || !a.lastToolWasEdit || a.lastToolOutput == "" {
		a.lastToolOutput = pruned
		a.lastToolIsError = toolErr != nil
		a.lastToolWasEdit = domaintool.NormalizeName(tc.Function.Name) == "edit"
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
	tcx turnCallContext,
	idx int,
	tc db.ToolCall,
	rawOutput string,
	toolErr error,
	approvalRendered bool,
	preserveEditOutput bool,
	afterCall func(tc db.ToolCall, output string, toolErr error),
	rich tool.ToolResult,
) {
	ctx, sink, sr, w, theme, render := tcx.ctx, tcx.sink, tcx.sr, tcx.w, tcx.theme, tcx.render
	_ = ctx
	a := e.agent
	msg, pruned := e.prepareFinalizedToolResult(idx, tc, rawOutput, toolErr, preserveEditOutput, sr, rich)

	if !approvalRendered {
		sr.CompleteToolCall(idx, tc.Function.Name, tc.Function.Arguments, toolErr != nil)
	}
	{
		var lineChanges *evidence.LineChanges
		if msg.Evidence != nil {
			lineChanges = msg.Evidence.LineChanges
		}
		normName := domaintool.NormalizeName(tc.Function.Name)
		livePreviewed := sr.DidStreamToolBody(idx)
		hasPendingRow := false
		if pending, ok := sr.(PendingWriteQuery); ok {
			hasPendingRow = pending.HasPendingWriteResult(idx)
		}
		hasPreviewAfter := false
		if inspector, ok := sr.(PreviewTailInspector); ok {
			hasPreviewAfter = inspector.HasPreviewAfter(idx)
		}
		bodyStreamed := livePreviewed || (preserveEditOutput && a.DidStreamLiveBody())
		// The proposed edit was streamed as +/- lines. Render the verified
		// one-line result beside that preview, not a duplicate full diff.
		// On terminal resize, history intentionally shows the authoritative
		// diff instead of the provisional argument preview.
		if normName == "edit" {
			bodyStreamed = false
		}
		resultHandled := false
		if (livePreviewed || hasPendingRow) && (normName == "write" || normName == "edit") {
			if toolErr != nil {
				if replacer, ok := sr.(WriteResultPresenter); ok {
					_ = replacer.TryCompleteWriteResult(idx, "└  Error (details below)")
				}
			} else {
				var rendered bytes.Buffer
				renderToolOutput(render, &rendered, theme, pruned, false, tc.Function.Name, tc.Function.Arguments, normName == "write", lineChanges)
				editDiffAlreadyShown := false
				if normName == "edit" {
					if ep, ok := sr.(EditPreviewPresenter); ok {
						editDiffAlreadyShown = ep.HasRenderedEditDiff(idx)
					}
				}
				if normName == "edit" && !editDiffAlreadyShown {
					if ep, ok := sr.(EditPreviewPresenter); ok && ep.ReplaceCompactEditOutput(idx, rendered.String()) {
						resultHandled = true
					} else if a.LiveSettings().CollapseResults {
						if line := verifiedToolSummaryLine(rendered.String()); line != "" {
							replaced := false
							if replacer, ok := sr.(WriteResultPresenter); ok {
								replaced = replacer.TryCompleteWriteResult(idx, line)
							}
							if replaced || hasPreviewAfter {
								resultHandled = true
							}
						}
					} else if replacer, ok := sr.(WriteResultPresenter); ok {
						// Compact row could not be expanded in place; clear the
						// receiving placeholder and let ToolOutput render the full diff.
						_ = replacer.TryCompleteWriteResult(idx, "└  Applied (diff below)")
					}
				} else if !resultHandled {
					if line := verifiedToolSummaryLine(rendered.String()); line != "" {
						replaced := false
						if replacer, ok := sr.(WriteResultPresenter); ok {
							replaced = replacer.TryCompleteWriteResult(idx, line)
						}
						if replaced || hasPreviewAfter {
							// Old previews may have scrolled away; their result must
							// not appear beneath an unrelated later file.
							resultHandled = true
						} else {
							if counter, ok := w.(*NewlineCounterWriter); ok {
								counter.EnsureNewline()
							}
							fmt.Fprintln(w, line)
							resultHandled = true
						}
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

// verifiedToolSummaryLine extracts the final └ summary from normal tool
// rendering. It must never return an unverified preview or a multiline diff.
func verifiedToolSummaryLine(rendered string) string {
	lines := strings.Split(strings.TrimRight(rendered, "\r\n"), "\n")
	if len(lines) == 0 {
		return ""
	}
	line := lines[len(lines)-1]
	if strings.HasPrefix(strings.TrimSpace(style.StripAnsi(line)), "└") {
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
