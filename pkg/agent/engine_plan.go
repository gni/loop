package agent

import (
	"errors"
	"fmt"
	"strings"

	"github.com/gni/loop/pkg/agent/run"
	"github.com/gni/loop/pkg/agent/tool"
	bashtool "github.com/gni/loop/pkg/agent/tool/bash"
	"github.com/gni/loop/pkg/db"
	domaintool "github.com/gni/loop/pkg/domain/tool"
	"github.com/gni/loop/pkg/ui/style"
)

type callPlan struct {
	call              db.ToolCall
	executor          tool.ToolExecutor
	output            string
	pruned            string
	toolErr           error
	skipped           bool
	dependencySkipped bool
	duplicateOf       string
	started           bool
	guardHit          bool
	approvalRendered  bool
	finalized         bool
	finalMsg          db.Message
	rich              tool.ToolResult
}

func (e *TurnEngine) prepareToolCallPlan(
	tcx turnCallContext,
	idx int,
	tc db.ToolCall,
	remainingCalls []db.ToolCall,
	isParallel bool,
	deferPresentation bool,
) (plan callPlan, halted bool, aborted bool) {
	ctx, sink, sr, loader, w, theme, render, assistantContent := tcx.ctx, tcx.sink, tcx.sr, tcx.loader, tcx.w, tcx.theme, tcx.render, tcx.assistantContent
	plan = callPlan{call: tc}
	e.agent.emit(Event{Type: "tool_execution_start", SessionID: e.policy.SessionKey, ToolCall: &tc})
	if ctx.Err() != nil {
		e.RecordInterruption(sink, remainingCalls, "cancelled before execution")
		return plan, true, false
	}
	if idx > 0 && !deferPresentation {
		// A streamed write with a reserved result row needs no extra spacing
		// during execution. Its completion is shown beside its own preview.
		inlineResult := false
		if tc.Function.Name == "write" || tc.Function.Name == "edit" {
			if pending, ok := sr.(PendingWriteQuery); ok {
				inlineResult = pending.HasPendingWriteResult(idx)
			}
		}
		if !inlineResult {
			if counter, ok := w.(*NewlineCounterWriter); ok {
				counter.EnsureActivityGap()
			} else {
				fmt.Fprint(w, strings.Repeat("\n", style.ActivityGapLines+1))
			}
		}
	}
	if !isParallel && e.agent != nil {
		e.agent.SetLiveBodyStreamed(false)
	}

	// In a concurrent batch, prepare and execute without printing headings.
	// Render each heading directly before its result, in model order, after
	// the workers complete. This keeps reads, searches, and plugin results
	// paired with the call that produced them.
	if !deferPresentation {
		e.ensureToolHeaderRendered(idx, tc, assistantContent, isParallel, sr, w, theme, render)
	}
	if e.policy.ToolBatch != nil {
		e.policy.ToolBatch.Start(idx)
	}

	bodyStreamed := !isParallel && sr.DidStreamToolBody(idx)
	// When batch_fail_fast is enabled in config, defer remaining mutating
	// actions after a failed prerequisite until the model inspects the failure.
	// Read-only inspections always continue; after a non-zero bash exit (not a
	// failed file edit or user rejection), independent verification checks also
	// continue. When batch_fail_fast is disabled (default), all calls run and a
	// concise runtime failure reminder is appended after the batch.
	if e.batchFailFastEnabled() && e.batchFailure != "" && !e.isBatchReadOnlyCall(tc) && (e.batchFailureHard || !e.isBatchVerificationCall(tc)) {
		plan.skipped, plan.dependencySkipped = true, true
		e.batchDependencySkipped = true
		plan.output = fmt.Sprintf("Not executed: earlier tool %s failed or reported syntax errors. Review its result, then issue any still-needed actions in a new turn. Read-only inspections may continue.", e.batchFailure)
		return plan, false, false
	}

	guardErr := e.checkGuardPreExecution(ctx, tc)
	if ctx.Err() != nil {
		e.RecordInterruption(sink, remainingCalls, "cancelled before execution")
		return plan, true, false
	}
	if guardErr != nil {
		plan.toolErr = guardErr
		plan.output = guardErr.Error()
		plan.guardHit = true
		return plan, false, false
	}

	if e.policy.ToolAllowlist != nil && !tool.IsAllowedTool(tc.Function.Name, e.policy.ToolAllowlist()) {
		plan.toolErr = fmt.Errorf("tool '%s' is not allowed for this agent", tc.Function.Name)
		plan.output = plan.toolErr.Error()
		plan.skipped = true
		return plan, false, false
	}
	if e.agent.Registry.IsDisabled(tc.Function.Name) {
		if domaintool.NormalizeName(tc.Function.Name) == "ask_user" {
			plan.toolErr = fmt.Errorf("tool %q is disabled; ask the user directly in plain text instead", tc.Function.Name)
		} else {
			plan.toolErr = fmt.Errorf("tool %q is disabled", tc.Function.Name)
		}
		plan.output = plan.toolErr.Error()
		plan.skipped = true
		return plan, false, false
	}
	if !run.ToolVisible(ctx, tc.Function.Name) {
		_, exists := e.agent.Registry.Lookup(tc.Function.Name)
		if !exists && e.agent.Registry.UnknownToolHook != nil {
			_, exists = e.agent.Registry.UnknownToolHook(tc.Function.Name)
		}
		if !exists {
			plan.toolErr = fmt.Errorf("unknown tool: %s", tc.Function.Name)
			plan.output = plan.toolErr.Error()
			plan.skipped = true
			return plan, false, false
		}
		if e.agent.Registry.IsHidden(tc.Function.Name) {
			plan.skipped = true
			if run.ToolVisible(ctx, "search_tools") {
				plan.output = fmt.Sprintf("Tool %q was not exposed for this step. Discover it with search_tools before calling it.", tc.Function.Name)
			} else {
				plan.output = fmt.Sprintf("Tool %q was not exposed for this step.", tc.Function.Name)
			}
			return plan, false, false
		}
		// Enabled, allowed, non-hidden tools whose schema was omitted only to
		// save prompt tokens remain callable directly; expose them for later steps.
		e.agent.exposeDiscoveredTools(ctx, tc.Function.Name)
	}

	executor, prepared, err := e.agent.Registry.Prepare(tc.Function.Name, tc.Function.Arguments)
	if err != nil {
		plan.toolErr = err
		plan.output = err.Error()
		plan.skipped = true
		return plan, false, false
	}
	tc.Function.Arguments = prepared
	plan.call = tc
	plan.executor = executor

	gateErr := e.verifyGuidedGate(ctx, sr, loader, tc)
	if ctx.Err() != nil {
		e.RecordInterruption(sink, remainingCalls, "cancelled before execution")
		return plan, true, false
	}
	if gateErr != nil {
		plan.toolErr = gateErr
		plan.output = gateErr.Error()
		plan.skipped = true
		if errors.Is(gateErr, errGuidedPlanAborted) {
			e.emitRejectedToolCall(tcx, idx, tc, plan.output, true, bodyStreamed, false)
			return plan, false, true
		}
		return plan, false, false
	}

	approvalRendered, approvalErr := e.requestApproval(ctx, sr, loader, w, theme, idx, tc)
	plan.approvalRendered = approvalRendered
	if ctx.Err() != nil {
		e.RecordInterruption(sink, remainingCalls, "cancelled before execution")
		return plan, true, false
	}
	if errors.Is(approvalErr, errToolApprovalRejected) {
		rejOutput, shouldAbort := e.promptRejectionFeedback(tc.Function.Name)
		if ctx.Err() != nil {
			e.RecordInterruption(sink, remainingCalls, "cancelled before execution")
			return plan, true, false
		}
		if shouldAbort {
			e.emitRejectedToolCall(tcx, idx, tc, rejOutput, !approvalRendered, bodyStreamed, false)
			return plan, false, true
		}
		plan.toolErr = approvalErr
		plan.output = rejOutput
		plan.skipped = true
		return plan, false, false
	}
	if approvalErr != nil {
		plan.toolErr, plan.output, plan.skipped = approvalErr, approvalErr.Error(), true
	}

	return plan, false, false
}

func (e *TurnEngine) batchFailFastEnabled() bool {
	if e == nil {
		return false
	}
	if e.agent != nil {
		if e.agent.LiveSettings().BatchFailFast {
			return true
		}
		e.agent.LLMProviderMu.RLock()
		hasAgentCfg := e.agent.Config != nil
		e.agent.LLMProviderMu.RUnlock()
		if hasAgentCfg {
			return false
		}
	}
	return e.config != nil && e.config.BatchFailFast
}

func (e *TurnEngine) isBatchReadOnlyCall(tc db.ToolCall) bool {
	if e.agent != nil && e.agent.Registry != nil && e.agent.Registry.Policy(tc.Function.Name, tc.Function.Arguments).ReadOnly {
		return true
	}
	return domaintool.NormalizeName(tc.Function.Name) == "bash" && bashtool.IsReadOnlyArguments(tc.Function.Arguments)
}

func (e *TurnEngine) isBatchVerificationCall(tc db.ToolCall) bool {
	return domaintool.NormalizeName(tc.Function.Name) == "bash" && bashtool.IsVerificationArguments(tc.Function.Arguments)
}
