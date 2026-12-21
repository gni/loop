package agent

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/domain/evidence"
	domaintool "github.com/gni/loop/pkg/domain/tool"
	"github.com/gni/loop/pkg/ui/style"
)

func formatRunningToolsLabel(plans []callPlan, completed []bool) string {
	type toolCount struct {
		name  string
		count int
	}
	var order []toolCount
	indexByName := make(map[string]int, len(plans))
	for i := range plans {
		if i < len(completed) && completed[i] {
			continue
		}
		p := &plans[i]
		if p.skipped || p.guardHit || p.duplicateOf != "" {
			continue
		}
		name := domaintool.NormalizeName(p.call.Function.Name)
		if name == "" {
			continue
		}
		if idx, exists := indexByName[name]; exists {
			order[idx].count++
		} else {
			indexByName[name] = len(order)
			order = append(order, toolCount{name: name, count: 1})
		}
	}
	if len(order) == 0 {
		return ""
	}
	formatEntry := func(tc toolCount) string {
		if tc.count > 1 {
			return fmt.Sprintf("%s (%d)", tc.name, tc.count)
		}
		return tc.name
	}
	switch len(order) {
	case 1:
		return "running " + formatEntry(order[0])
	case 2:
		return "running " + formatEntry(order[0]) + ", " + formatEntry(order[1])
	default:
		remaining := 0
		for _, tc := range order[2:] {
			remaining += tc.count
		}
		return fmt.Sprintf("running %s, %s +%d", formatEntry(order[0]), formatEntry(order[1]), remaining)
	}
}

func (e *TurnEngine) ExecuteToolCalls(
	ctx context.Context,
	assistantMsg *db.Message,
	sink HistorySink,
	sr StreamRenderer,
	loader EngineLoader,
	w io.Writer,
	theme style.UITheme,
	render EngineRenderer,
	afterCall func(tc db.ToolCall, output string, toolErr error),
) (halted bool, aborted bool) {
	a := e.agent
	if a == nil || assistantMsg == nil {
		return false, false
	}
	e.batchFailure = ""
	e.batchFailureHard = false
	e.batchDependencySkipped = false
	defer func() {
		e.batchFailure = ""
		e.batchFailureHard = false
		e.batchDependencySkipped = false
	}()
	defer func() {
		if marker, ok := sr.(PendingWritePresenter); ok {
			marker.MarkPendingWriteResults("Not executed")
		}
	}()

	calls := assistantMsg.ToolCalls
	if len(calls) == 0 {
		return false, false
	}

	for i := 0; i < len(calls); {
		if j := e.parallelBatchEnd(calls, i); j-i > 1 {
			halted, aborted := e.executeToolCallsParallelRange(ctx, assistantMsg, i, j, sink, sr, loader, w, theme, render, afterCall)
			if halted || aborted {
				return halted, aborted
			}
			i = j
			continue
		}

		halted, aborted := e.ExecuteToolCallAt(ctx, i, calls[i], calls[i:], assistantMsg.Content, sink, sr, loader, w, theme, render, afterCall)
		if halted || aborted {
			if aborted {
				e.RecordInterruption(sink, calls[i+1:], "aborted by user")
			}
			return halted, aborted
		}
		i++
	}
	return false, false
}

// ExecuteToolCallAt runs one completed call through the same allowlist,
// schema, approval, observation and hook checks as the batch executor. It
// keeps the original batch index for inline completion and lifecycle events.
type turnCallContext struct {
	ctx              context.Context
	sink             HistorySink
	sr               StreamRenderer
	loader           EngineLoader
	w                io.Writer
	theme            style.UITheme
	render           EngineRenderer
	assistantContent string
}

func (e *TurnEngine) ExecuteToolCallAt(
	ctx context.Context, idx int, tc db.ToolCall, remaining []db.ToolCall,
	assistantContent string, sink HistorySink, sr StreamRenderer,
	loader EngineLoader, w io.Writer, theme style.UITheme,
	render EngineRenderer,
	afterCall func(db.ToolCall, string, error),
) (halted bool, aborted bool) {
	tcx := turnCallContext{
		ctx:              ctx,
		sink:             sink,
		sr:               sr,
		loader:           loader,
		w:                w,
		theme:            theme,
		render:           render,
		assistantContent: assistantContent,
	}
	if e.agent != nil && e.policy.AgentName == "" && tc.ID != "" {
		e.agent.SetActiveParallelBatch([]string{tc.ID})
		defer e.agent.ClearLiveParallelBatch()
	}
	liveRepaint := e.agent != nil && e.policy.AgentName == "" && e.agent.OnRepaintActiveTurn != nil && !e.agent.LiveSettings().NativeScroll
	repaintedSingle := false
	repaintSingle := func() {
		if !liveRepaint {
			return
		}
		if e.agent.OnRepaintActiveTurn() {
			if view, ok := sr.(TrackedRowInvalidator); ok {
				view.InvalidateTrackedRows()
			}
		}
	}
	if liveRepaint && tc.ID != "" {
		hasInlineWrite := false
		if tc.Function.Name == "write" || tc.Function.Name == "edit" {
			if pending, ok := sr.(PendingWriteQuery); ok {
				hasInlineWrite = pending.HasPendingWriteResult(idx)
			}
		}
		if !hasInlineWrite {
			hasPreviewAfter := false
			if inspector, ok := sr.(PreviewTailInspector); ok && inspector.HasPreviewAfter(idx) {
				hasPreviewAfter = true
			}
			if domaintool.NormalizeName(tc.Function.Name) == "subagent" || hasPreviewAfter {
				repaintedSingle = true
				repaintSingle()
				if hasPreviewAfter {
					if resetter, ok := sr.(UnexecutedPreviewResetter); ok {
						resetter.ResetUnexecutedPreviews(idx + 1)
					}
				}
			}
		}
	}
	plan, halted, aborted := e.prepareToolCallPlan(tcx, idx, tc, remaining, false, repaintedSingle)
	if halted || aborted {
		if repaintedSingle {
			e.agent.ClearLiveParallelBatch()
			repaintSingle()
		}
		return halted, aborted
	}
	tc = plan.call
	if plan.skipped {
		if repaintedSingle {
			msg := e.prepareRejectedToolResult(idx, tc, plan.output, plan.dependencySkipped, sr)
			sink.Append(msg)
			repaintSingle()
			return false, false
		}
		e.emitRejectedToolCall(tcx, idx, tc, plan.output, !plan.approvalRendered, sr.DidStreamToolBody(idx), plan.dependencySkipped)
		return false, false
	}
	if !plan.guardHit {
		hookOut, hookErr := e.checkBeforeHook(tc)
		if ctx.Err() != nil {
			e.RecordInterruption(sink, remaining, "cancelled before execution")
			if repaintedSingle {
				e.agent.ClearLiveParallelBatch()
				repaintSingle()
			}
			return true, false
		}
		if hookErr != nil {
			plan.output, plan.toolErr = hookOut, hookErr
			plan.rich.Evidence = &evidence.Record{Kind: "tool", Target: tc.Function.Name, Outcome: evidence.NotExecuted}
		} else {
			if loader != nil {
				if name := domaintool.NormalizeName(tc.Function.Name); name != "" {
					loader.SetStatusLabel("running " + name)
				} else {
					loader.ShowDots()
				}
				defer loader.ShowDots()
			}
			var repaintedDuringExec bool
			plan.rich, plan.toolErr, repaintedDuringExec = e.executeToolWithProgress(plan.executor, tc, sr, repaintSingle)
			if repaintedDuringExec && liveRepaint {
				repaintedSingle = true
			}
			plan.output = plan.rich.Output
			if ctx.Err() != nil {
				retainCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
				e.recordInterruptedCall(retainCtx, sink, tc, "cancelled during execution", plan.rich)
				cancel()
				if len(remaining) > 1 {
					e.RecordInterruption(sink, remaining[1:], "cancelled before execution")
				}
				if repaintedSingle {
					e.agent.ClearLiveParallelBatch()
					repaintSingle()
				}
				return true, false
			}
			plan.output, plan.toolErr = e.applyAfterHook(tc, plan.output, plan.toolErr)
		}
	}
	if repaintedSingle {
		msg, pruned := e.prepareFinalizedToolResult(idx, tc, plan.output, plan.toolErr, true, sr, plan.rich)
		sink.Append(msg)
		if afterCall != nil {
			afterCall(tc, pruned, plan.toolErr)
		}
		repaintSingle()
	} else {
		e.finalizeToolCall(tcx, idx, tc, plan.output, plan.toolErr, plan.approvalRendered, true, afterCall, plan.rich)
	}
	if e.consecutiveGuardRejections >= e.guard.maxConsecutiveCalls {
		if len(remaining) > 1 {
			e.RecordInterruption(sink, remaining[1:], "loop protection halted execution")
		}
		e.emitHaltNotice(sink, w, theme)
		return true, false
	}
	return false, false
}

func (e *TurnEngine) executeToolCallsParallelRange(
	ctx context.Context,
	assistantMsg *db.Message,
	startIndex, endIndex int,
	sink HistorySink,
	sr StreamRenderer,
	loader EngineLoader,
	w io.Writer,
	theme style.UITheme,
	render EngineRenderer,
	afterCall func(tc db.ToolCall, output string, toolErr error),
) (halted bool, aborted bool) {
	a := e.agent
	calls := assistantMsg.ToolCalls[startIndex:endIndex]
	plans := make([]callPlan, len(calls))

	tcx := turnCallContext{
		ctx:              ctx,
		sink:             sink,
		sr:               sr,
		loader:           loader,
		w:                w,
		theme:            theme,
		render:           render,
		assistantContent: assistantMsg.Content,
	}
	seenBatch := make(map[string]string, len(calls))
	for batchIndex, tc := range calls {
		callIndex := startIndex + batchIndex
		plan, halted, aborted := e.prepareToolCallPlan(tcx, callIndex, tc, assistantMsg.ToolCalls[callIndex:], true, true)
		if halted || aborted {
			reason := "cancelled before execution"
			if aborted {
				reason = "aborted by user"
				e.RecordInterruption(sink, assistantMsg.ToolCalls[callIndex+1:], reason)
			}
			e.RecordInterruption(sink, assistantMsg.ToolCalls[startIndex:callIndex], reason)
			return halted, aborted
		}
		if !plan.skipped && !plan.guardHit {
			callKey := buildCallKey(plan.call.Function.Name, plan.call.Function.Arguments)
			if firstID, duplicate := seenBatch[callKey]; duplicate {
				plan.duplicateOf = firstID
				plan.output = fmt.Sprintf("Duplicate of earlier call %s in the same batch; reuse its result.", firstID)
			} else {
				seenBatch[callKey] = plan.call.ID
			}
		}
		plans[batchIndex] = plan
	}

	workers := max(a.GetLimits().ParallelToolWorkers, 1)
	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup
	// Parallel workers never stream live stdout directly to the terminal; clear
	// the shared flag once on the foreground goroutine before spawning workers.
	a.SetLiveBodyStreamed(false)
	a.SetSuppressLiveWriter(true)
	defer a.SetSuppressLiveWriter(false)
	if loader != nil {
		if label := formatRunningToolsLabel(plans, nil); label != "" {
			loader.SetStatusLabel(label)
		} else {
			loader.ShowDots()
		}
		defer loader.ShowDots()
	}

	liveRepaint := e.policy.AgentName == "" && a.OnRepaintActiveTurn != nil && !a.LiveSettings().NativeScroll
	repainted := false
	repaintBatch := func() {
		if !liveRepaint {
			return
		}
		if a.OnRepaintActiveTurn() {
			repainted = true
			if view, ok := sr.(TrackedRowInvalidator); ok {
				view.InvalidateTrackedRows()
			}
		}
	}
	if liveRepaint {
		batchIDs := make([]string, 0, len(plans))
		for i := range plans {
			if plans[i].call.ID != "" {
				batchIDs = append(batchIDs, plans[i].call.ID)
			}
		}
		a.SetActiveParallelBatch(batchIDs)
		defer a.ClearLiveParallelBatch()
	}

	// Tool execution runs concurrently across all calls in the batch. In
	// interactive paged mode, every call appears collapsed right away and its
	// result expands directly under its own header the moment that worker ends,
	// while conversation history still persists results in strict model order.
	ready := make(chan int, len(plans))

	for i := range plans {
		plan := &plans[i]
		if plan.skipped || plan.guardHit || plan.duplicateOf != "" {
			ready <- i
			continue
		}
		if ctx.Err() != nil {
			plan.toolErr = ctx.Err()
			plan.output = "cancelled before execution"
			ready <- i
			continue
		}

		if hookOut, hookErr := e.checkBeforeHook(plan.call); hookErr != nil {
			plan.output, plan.toolErr = hookOut, hookErr
			plan.rich.Evidence = &evidence.Record{Kind: "tool", Target: plan.call.Function.Name, Outcome: evidence.NotExecuted}
			ready <- i
			continue
		}

		wg.Add(1)
		go func(i int, p *callPlan) {
			defer wg.Done()
			defer func() { ready <- i }()
			// Lightweight state updates, background task waits, and delegated
			// subagents do not do local disk I/O and must never starve sibling
			// codebase reads or wait behind slow local workers.
			if !bypassesParallelIOSem(p.call.Function.Name) {
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-ctx.Done():
					p.toolErr = ctx.Err()
					p.output = "error: tool execution interrupted (cancelled before execution)"
					return
				}
			}

			if ctx.Err() != nil {
				p.toolErr = ctx.Err()
				p.output = "error: tool execution interrupted (cancelled during execution)"
				return
			}

			p.started = true
			rich, err := executeToolCallPrepared(executionContext(e, a), p.executor, p.call)
			p.rich = rich
			if ctx.Err() != nil {
				p.toolErr = ctx.Err()
				p.output = "error: tool execution interrupted (cancelled during execution)"
				return
			}
			p.output, p.toolErr = e.applyAfterHook(p.call, rich.Output, err)
		}(i, plan)
	}

	// Render all parallel calls immediately in their collapsed running state
	// once workers have launched, without waiting for the first call to finish.
	if liveRepaint && ctx.Err() == nil {
		repaintBatch()
	}

	go func() {
		wg.Wait()
		close(ready)
	}()

	shouldHalt := false
	completed := make([]bool, len(plans))
	next := 0
	refresh := time.NewTicker(33 * time.Millisecond)
	defer refresh.Stop()
	for ready != nil {
		var batchReady []int
		select {
		case completedIndex, ok := <-ready:
			if !ok {
				ready = nil
				continue
			}
			batchReady = append(batchReady, completedIndex)
		case <-refresh.C:
			a.refreshStreamPresentation(sr)
			if liveRepaint && a.ConsumeLiveStatusDirty() {
				repaintBatch()
			}
			continue
		}
		// Coalesce completions already queued in ready so simultaneous fast
		// reads do not trigger redundant back-to-back active-step repaints.
		for draining := true; draining && ready != nil; {
			select {
			case nextIdx, ok := <-ready:
				if !ok {
					ready = nil
					draining = false
				} else {
					batchReady = append(batchReady, nextIdx)
				}
			default:
				draining = false
			}
		}
		for _, idx := range batchReady {
			completed[idx] = true
		}
		if loader != nil {
			if label := formatRunningToolsLabel(plans, completed); label != "" {
				loader.SetStatusLabel(label)
			} else {
				loader.ShowDots()
			}
		}

		if liveRepaint {
			if ctx.Err() == nil {
				for _, idx := range batchReady {
					plan := &plans[idx]
					callIndex := startIndex + idx
					var msg db.Message
					var pruned string
					if plan.duplicateOf != "" {
						msg = e.prepareDuplicateToolResult(callIndex, plan.call, plan.output, sr)
						pruned = plan.output
					} else if plan.skipped {
						msg = e.prepareRejectedToolResult(callIndex, plan.call, plan.output, plan.dependencySkipped, sr)
						pruned = plan.output
					} else {
						msg, pruned = e.prepareFinalizedToolResult(callIndex, plan.call, plan.output, plan.toolErr, false, sr, plan.rich)
					}
					plan.finalMsg = msg
					plan.pruned = pruned
					plan.finalized = true
					a.SetLiveToolResult(msg)
					if plan.guardHit && e.consecutiveGuardRejections >= e.guard.maxConsecutiveCalls {
						shouldHalt = true
					}
				}
				repaintBatch()
			}
			for next < len(plans) && completed[next] {
				if ctx.Err() != nil {
					break
				}
				plan := &plans[next]
				sink.Append(plan.finalMsg)
				if afterCall != nil && plan.duplicateOf == "" && !plan.skipped {
					afterCall(plan.call, plan.pruned, plan.toolErr)
				}
				next++
			}
			continue
		}

		for next < len(plans) && completed[next] {
			if ctx.Err() != nil {
				// Drain worker completions before returning; do not render results
				// that would suggest a cancelled tool completed normally.
				break
			}
			plan := &plans[next]
			callIndex := startIndex + next
			if callIndex > 0 {
				if counter, ok := w.(*NewlineCounterWriter); ok {
					counter.EnsureActivityGap()
				} else {
					fmt.Fprint(w, strings.Repeat("\n", style.ActivityGapLines+1))
				}
			}
			e.ensureToolHeaderRendered(callIndex, plan.call, assistantMsg.Content, false, sr, w, theme, render)
			if plan.duplicateOf != "" {
				e.emitDuplicateToolCall(tcx, callIndex, plan.call, plan.output)
			} else if plan.skipped {
				e.emitRejectedToolCall(tcx, callIndex, plan.call, plan.output, !plan.approvalRendered, false, plan.dependencySkipped)
			} else {
				e.finalizeToolCall(tcx, callIndex, plan.call, plan.output, plan.toolErr, plan.approvalRendered, false, afterCall, plan.rich)
			}
			if plan.guardHit && e.consecutiveGuardRejections >= e.guard.maxConsecutiveCalls {
				shouldHalt = true
			}
			next++
		}
	}
	if ctx.Err() != nil {
		// All workers have completed, so their started flags are stable.
		// Calls cancelled while queued must not claim an unknown side effect.
		retainCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		for i := next; i < len(plans); i++ {
			if plans[i].finalized {
				sink.Append(plans[i].finalMsg)
				if afterCall != nil && plans[i].duplicateOf == "" && !plans[i].skipped {
					afterCall(plans[i].call, plans[i].pruned, plans[i].toolErr)
				}
				continue
			}
			reason := "cancelled before execution"
			if plans[i].started {
				reason = "cancelled during execution"
			}
			e.recordInterruptedCall(retainCtx, sink, assistantMsg.ToolCalls[startIndex+i], reason, plans[i].rich)
		}
		e.RecordInterruption(sink, assistantMsg.ToolCalls[endIndex:], "cancelled before execution")
		if liveRepaint {
			a.ClearLiveParallelBatch()
			repaintBatch()
		}
		return true, false
	}

	if repainted {
		if resetter, ok := sr.(UnexecutedPreviewResetter); ok {
			resetter.ResetUnexecutedPreviews(endIndex)
		}
	}
	if shouldHalt {
		e.RecordInterruption(sink, assistantMsg.ToolCalls[endIndex:], "loop protection halted execution")
		if liveRepaint {
			a.ClearLiveParallelBatch()
			e.emitHaltNotice(sink, w, theme)
			repaintBatch()
		} else {
			e.emitHaltNotice(sink, w, theme)
		}
		return true, false
	}
	return false, false
}
