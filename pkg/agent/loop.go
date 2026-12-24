package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/gni/loop/pkg/agent/run"
	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/domain/message"
	domaintool "github.com/gni/loop/pkg/domain/tool"
	"github.com/gni/loop/pkg/ui/style"
)

func (a *Agent) formatTurnElapsedLine(startTime time.Time, theme style.UITheme, showMicroseconds bool) string {
	if a != nil && a.UI != nil {
		if p, ok := a.UI.(TurnStatusPresenter); ok {
			return p.FormatTurnElapsed(startTime, theme, showMicroseconds)
		}
	}
	now := time.Now()
	return fmt.Sprintf("%s (%s)", style.FormatElapsedDuration(now.Sub(startTime), showMicroseconds), now.Format("15:04:05"))
}

func (a *Agent) formatCompletionBadge(tokens int, theme style.UITheme) string {
	if a != nil && a.UI != nil {
		if p, ok := a.UI.(TurnStatusPresenter); ok {
			return p.FormatCompletionTokensBadge(tokens, theme)
		}
	}
	if tokens >= 1000 {
		return fmt.Sprintf("↓ %.1fk out · ", float64(tokens)/1000.0)
	}
	return fmt.Sprintf("↓ %d out · ", tokens)
}

func (a *Agent) formatNotice(text, level string, theme style.UITheme) string {
	if a != nil && a.UI != nil {
		if p, ok := a.UI.(TurnStatusPresenter); ok {
			return p.FormatSystemNotice(text, level, theme)
		}
	}
	return text
}

func (a *Agent) renderTurnError(w io.Writer, ncw io.Writer, sink HistorySink, err error, ctxErr error, isNonInteractive bool, theme style.UITheme) {
	if ctxErr != nil {
		if !isNonInteractive {
			fmt.Fprintln(w)
			cancelStyle := style.NewStyle().Foreground(theme.Error).Italic(true)
			fmt.Fprintln(w, cancelStyle.Render("[operation cancelled]"))
		}
		return
	}

	errStyle := style.NewStyle().Foreground(theme.Error).Bold(true)
	if isNonInteractive {
		fmt.Fprintf(ncw, "\n%s %v\n", errStyle.Render("Error during generation:"), err)
		return
	}

	fmt.Fprintln(w)
	if a.UI != nil {
		a.UI.RenderGenerationError(w, err.Error(), theme)
	} else {
		fmt.Fprintf(w, "\n%s %v\n", errStyle.Render("Error during generation:"), err)
	}
	sink.Append(db.Message{Role: "error", Content: err.Error()})
}

func (a *Agent) setupTurnToolStream(sr StreamRenderer, loader *turnLoader, batch *ToolBatch) *toolStreamSequencer {
	toolStream := newToolStreamSequencer(sr, true)
	toolStream.SetBatch(batch)
	// Previews follow model order in both execution modes. Execution
	// results remain paired with their call even when workers finish
	// out of order. The execution policy is unchanged.
	toolStream.DeferFollowingCalls()
	// ExecuteToolCallAt repaints earlier calls in place whenever the
	// interactive viewport supports active-turn repaints, regardless of
	// whether execution runs in parallel, sequential, guided, or eco mode.
	if a.OnRepaintActiveTurn != nil && !a.LiveSettings().NativeScroll {
		toolStream.AllowParallelReadOnlyPreviews()
	}
	if presenter, ok := sr.(interface{ SetSequentialToolResults(bool) }); ok {
		presenter.SetSequentialToolResults(true)
	}
	// Streaming previews never execute tools. Only the finalized assistant
	// message accepted by the runner can authorize execution.
	presenter, ok := sr.(interface {
		ShowLiveToolContent(int, string, string, string)
		EndLiveToolContent()
	})
	if !ok {
		// Keep the original stream mode if the renderer has no live view.
		toolStream = newToolStreamSequencer(sr, true)
		toolStream.SetBatch(batch)
		return toolStream
	}
	toolStream.PreviewOnly()
	toolStream.SetLiveContentCallback(func(index int, name, path, delta string) {
		// Ctrl+O may change this setting while the provider is streaming.
		// Apply it before every chunk, including the first of a new file.
		live := a.LiveSettings()
		if view, ok := sr.(LiveCollapsePresenter); ok {
			view.SetLiveCollapse(live.CollapseResults)
		}
		if (name == "write" || name == "edit") && !live.StreamWrites {
			delta = ""
		}
		presenter.ShowLiveToolContent(index, name, path, delta)
	})
	toolStream.SetEditDiffPreview(func(name, arguments string) string {
		return PreviewToolDiff(a, name, arguments)
	})
	toolStream.SetOnReady(func(_ int, _, _ string) {
		presenter.EndLiveToolContent()
	})
	if loader != nil {
		toolStream.SetProgressCallback(func(index int, name, _ string, _ int) {
			fields := strings.Fields(name)
			if len(fields) == 0 {
				return
			}
			toolName := domaintool.NormalizeName(fields[0])
			label := "streaming " + toolName
			if index > 0 {
				label = fmt.Sprintf("streaming %s (%d calls)", toolName, index+1)
			}
			loader.SetStatusLabel(label)
		})
	}
	return toolStream
}

func (a *Agent) RunAgentLoop(ctx context.Context, w io.Writer, messages *[]db.Message, prompt string, allowlist []string, theme style.UITheme, isNonInteractive bool, sessionID string) (result RunResult, runErr error) {
	ctx, releaseContext := a.withLifetime(ctx)
	defer releaseContext()
	if err := ctx.Err(); err != nil {
		return RunResult{Status: RunCancelled, Error: err.Error()}, err
	}
	prompt = strings.TrimSpace(prompt)
	hasInput := prompt != "" || len(a.InputBlocks) > 0 || a.HasStagedAttachments()
	ctx = run.WithObjective(ctx, prompt)
	if hasInput {
		ctx = run.WithTask(run.WithPlan(ctx, a.GetTodos), db.NewUUID(), prompt)
	}
	ctx, runConfig, snapshotErr := a.SnapshotRun(ctx)
	if snapshotErr != nil {
		return RunResult{Status: RunFailed, Error: snapshotErr.Error()}, snapshotErr
	}
	if runConfig == nil {
		err := fmt.Errorf("configuration is unavailable")
		return RunResult{Status: RunFailed, Error: err.Error()}, err
	}
	a.MessagesMu.RLock()
	inherited := delegationUserInstructions(*messages)
	a.MessagesMu.RUnlock()
	ctx = run.WithDelegationInstructions(ctx, inherited)
	operationCtx := ctx
	a.SetTurnState(w, ctx, theme)
	defer a.ClearTurnState()
	if a.persistenceError() != nil {
		a.MessagesMu.RLock()
		snapshot := message.CloneAll(*messages)
		a.MessagesMu.RUnlock()
		if err := a.CheckpointSession(ctx, sessionID, snapshot); err != nil {
			return (RunResult{}).WithErrorContext(ctx, err), err
		}
	}
	a.SetActiveSessionID(sessionID)
	if hasInput && a.subagentDepth == 0 && a.TurnBackups != nil {
		backupTurnID := a.TurnBackups.BeginTurn(prompt)
		defer a.TurnBackups.EndTurn(backupTurnID)
	}
	result.Status = RunCompleted
	if err := runConfig.Nostop.Validate(); err != nil {
		result.Status = RunFailed
		result.Error = err.Error()
		return result, err
	}
	nostop := runConfig.Nostop.Enabled()
	a.MessagesMu.RLock()
	repaired, changed := message.RecoverToolHistory(*messages)
	a.MessagesMu.RUnlock()
	if changed {
		if sessionID != "" {
			if err := a.rewriteSession(ctx, sessionID, repaired); err != nil {
				return RunResult{Status: RunFailed, Error: err.Error()}, err
			}
		}
		a.MessagesMu.Lock()
		*messages = repaired
		a.MessagesMu.Unlock()
	}
	a.MessagesMu.RLock()
	startedAt := len(*messages)
	a.MessagesMu.RUnlock()
	a.clearPersistenceError()
	a.emit(Event{Type: "agent_start", SessionID: sessionID})
	defer func() {
		if operationCtx.Err() != nil {
			// Preserve completed work and partial output after cancellation, with
			// one bounded checkpoint instead of abandoning it or waiting forever.
			flushCtx, cancel := context.WithTimeout(context.WithoutCancel(operationCtx), 2*time.Second)
			a.MessagesMu.RLock()
			snapshot := message.CloneAll(*messages)
			a.MessagesMu.RUnlock()
			if err := a.CheckpointSession(flushCtx, sessionID, snapshot); err != nil {
				a.recordPersistenceError(fmt.Errorf("checkpoint cancelled turn: %w", err))
			}
			cancel()
		}
		if persistenceErr := a.persistenceError(); persistenceErr != nil && !errors.Is(runErr, persistenceErr) {
			runErr = errors.Join(runErr, persistenceErr)
		}
		// The inference context is cancelled by cleanup before this defer runs.
		// Only the operation context can distinguish cancellation from failure.
		result = result.WithErrorContext(operationCtx, runErr)
		result.TaskState = run.EndTask(operationCtx, result.Status)
		a.MessagesMu.RLock()
		if startedAt <= len(*messages) {
			result.Messages = message.CloneAll((*messages)[startedAt:])
		}
		a.MessagesMu.RUnlock()
		if err := a.sendEvent(Event{Type: "agent_end", SessionID: sessionID, Result: &result}); err != nil {
			outputErr := fmt.Errorf("event output: %w", err)
			a.recordPersistenceError(outputErr)
			runErr = errors.Join(runErr, outputErr)
			result = result.WithErrorContext(operationCtx, runErr)
			result.TaskState = run.EndTask(operationCtx, result.Status)
		}
	}()
	if !hasInput {
		return result, runErr
	}

	startTime := a.beginTurnStartTime()
	defer a.clearTurnStartTime()

	writerToUse := w
	rawW := UnwrapWriter(writerToUse)

	var loader *turnLoader
	if a.UI != nil && !isNonInteractive {
		loader = a.newTurnLoader(ctx, rawW, theme, startTime)
		a.setCurrentLoader(loader)
		defer func() {
			a.setCurrentLoader(nil)
			loader.Stop()
		}()
	}

	liveTheme := func() style.UITheme {
		live := a.LiveSettings()
		if live.Theme == "" && live.SyntaxTheme == "" {
			return theme
		}
		return style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)
	}

	timePrinted := false
	defer func() {
		if !timePrinted {
			showMicros := a.LiveSettings().ShowMicroseconds
			curTheme := liveTheme()
			fmt.Fprintln(writerToUse)
			if isNonInteractive {
				fmt.Fprintln(writerToUse, a.formatTurnElapsedLine(startTime, curTheme, showMicros))
			} else {
				// Keep the elapsed-time text on the last occupied scroll row.
				// The reserved row beneath it is already the status-bar gap.
				fmt.Fprint(writerToUse, a.formatTurnElapsedLine(startTime, curTheme, showMicros))
			}
		}
	}()

	// The runtime owns a different history slice from the REPL until the
	// turn returns. Live redraws need this slice, including completed tool
	// steps from the current turn, plus the renderer's uncommitted inference.
	a.CurrentStreamMu.Lock()
	a.CurrentHistorySnapshot = func() []db.Message {
		a.MessagesMu.RLock()
		defer a.MessagesMu.RUnlock()
		return message.CloneAll(*messages)
	}
	a.CurrentStreamMu.Unlock()
	defer func() {
		a.CurrentStreamMu.Lock()
		a.CurrentHistorySnapshot = nil
		a.CurrentStreamMu.Unlock()
	}()

	if err := ctx.Err(); err != nil {
		return result, err
	}
	a.appendTurnInput(messages, prompt, sessionID)
	if a.Guided != nil {
		taskID := ""
		if current := run.TaskSnapshot(ctx); current != nil {
			taskID = current.ID
		}
		a.Guided.BeginTask(taskID, a.GetTodos())
		if a.Guided.IsPlanApproved() {
			run.TrackPlan(ctx)
		}
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	maxSteps := runConfig.MaxReasoningSteps
	if maxSteps <= 0 {
		maxSteps = 30
	}

	engine := NewTurnEngine(a, EnginePolicy{
		SessionKey:    sessionID,
		ToolAllowlist: func() []string { return allowlist },
		AllowApproval: true,
		RunHooks:      true,
		GuidedMode:    runConfig.GuidedMode,
		Config:        runConfig,
	})
	sink := NewAgentSink(a, messages, sessionID)
	timer := a.Timing
	if timer == nil {
		timer = NewTimingRecorder()
	}
	lastToolTrailingNewlines := 0

	var (
		globalPromptTokensEst, effectiveLimit int
		lastStreamTokens                      int
		sr                                    StreamRenderer
		ncw                                   *NewlineCounterWriter
		toolStream                            *toolStreamSequencer
		batch                                 *ToolBatch
		syncPostTurnStatus                    func()
	)
	closePending := func() {
		if batch != nil {
			batch.CancelUnfinished()
		}
		if marker, ok := sr.(PendingWritePresenter); ok {
			marker.MarkPendingWriteResults("Not executed")
		}
	}
	driver := run.Driver{
		Observe: a.RunObserver(sessionID),
		Prepare: func(ctx context.Context, iter int) error {
			result.Turns = iter
			if err := a.persistenceError(); err != nil {
				return err
			}
			hadQueuedInput := false
			if iter > 1 && a.NextInput != nil {
				for _, input := range a.NextInput() {
					if input.Role == "user" && (input.ContextKind == "" || input.ContextKind == "instruction") {
						run.AddInstruction(ctx, input.Content)
						input.ContextKind = "instruction"
						engine.UserSteered()
						hadQueuedInput = true
					}
					sink.Append(input)
				}
			}
			var err error
			globalPromptTokensEst, effectiveLimit, err = a.prepareAgentStep(ctx, messages, allowlist, sessionID, iter, lastToolTrailingNewlines, hadQueuedInput, engine, sink, timer, writerToUse, theme)
			return err
		},
		Infer: func(ctx context.Context, iter int) (*db.Message, error) {
			var inferState turnInferResult
			inferState, err := a.runTurnInfer(ctx, iter, turnInferParams{
				messages:              messages,
				sessionID:             sessionID,
				prompt:                prompt,
				runConfig:             runConfig,
				allowlist:             allowlist,
				loader:                loader,
				timer:                 timer,
				writerToUse:           writerToUse,
				rawW:                  rawW,
				isNonInteractive:      isNonInteractive,
				globalPromptTokensEst: globalPromptTokensEst,
				effectiveLimit:        effectiveLimit,
				liveTheme:             liveTheme,
			})
			ncw, sr, batch, toolStream = inferState.ncw, inferState.sr, inferState.batch, inferState.toolStream
			lastStreamTokens = inferState.lastStreamTokens
			return inferState.msg, err
		},
		Record: func(ctx context.Context, iter int, assistantMsg *db.Message) error {
			toolStream.Reconcile(assistantMsg.ToolCalls)
			batch.Seal(assistantMsg.ToolCalls)
			assistantMsg.ReasoningDuration = sr.GetReasoningDuration()
			a.DebugLogLLMResponse(sessionID, iter, assistantMsg, a.LastGenerationDuration())
			sink.Append(*assistantMsg)
			syncPostTurnStatus = a.postTurnStatusSync(messages, allowlist, assistantMsg, lastStreamTokens, rawW, isNonInteractive, liveTheme)
			return a.persistenceError()
		},
		Complete: func(ctx context.Context, iter int, assistantMsg *db.Message) error {
			result.Text = assistantMsg.Content
			// A usable final reply ends the objective in every pacing mode.
			// Nonstop extends tool execution and recovery, not completed work.
			if nostop {
				ncw.EnsureNewline()
			}
			timePrinted = true
			a.renderFinalAgentTurn(assistantMsg, sr, loader, rawW, writerToUse, sessionID, startTime, liveTheme())
			syncPostTurnStatus()
			return nil
		},
		CompletionReminder: func(ctx context.Context, iter int, reminder string) error {
			if syncPostTurnStatus != nil {
				syncPostTurnStatus()
			}
			if ncw != nil {
				lastToolTrailingNewlines = ncw.TrailingNewlines()
			}
			sink.Append(db.Message{Role: "user", ContextKind: "runtime", Content: reminder})
			return a.persistenceError()
		},
		Execute: func(ctx context.Context, iter int, assistantMsg *db.Message) error {
			syncPostTurnStatus()

			timer.Time("tool", "start")
			halted, aborted := a.runTurnToolCalls(ctx, engine, batch, toolStream, assistantMsg, true, sink, sr, loader, ncw, liveTheme(), sessionID, iter)
			timer.Time("tool", "end")

			// Tool execution may run without provider chunks. Handle queued Ctrl+O
			// after the tool results have entered saved conversation history.
			a.refreshStreamPresentation(sr)
			if halted || aborted {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return run.ErrBlocked
			}
			lastToolTrailingNewlines = ncw.TrailingNewlines()
			return a.persistenceError()
		},
		Compact: func(ctx context.Context) error {
			closePending()
			a.MessagesMu.RLock()
			msgCount := len(*messages)
			a.MessagesMu.RUnlock()
			if msgCount <= 4 {
				return fmt.Errorf("current input exceeds the local model context")
			}
			a.emit(Event{Type: "retry", SessionID: sessionID, Output: "compacting context after provider context rejection"})
			compacted, err := a.CompressHistoryWithOutcome(ctx, messages, sessionID, theme, writerToUse)
			if err != nil {
				return err
			}
			if !compacted {
				return fmt.Errorf("unable to compact conversation history further")
			}
			engine.HistoryCompacted()
			return nil
		},
		IsContextOverflow: IsContextOverflow,
		IsRecoverable:     IsRecoverableInferenceError,
		Interrupted: func(ctx context.Context, iter int, msg *db.Message, err error) error {
			closePending()
			if msg != nil && (msg.Content != "" || msg.ReasoningContent != "") {
				partial := *msg
				partial.ToolCalls = nil
				partial.StopReason = "interrupted"
				sink.Append(partial)
			}
			return a.persistenceError()
		},
		Pause: func(ctx context.Context, iter, failures int) error {
			if failures > 0 {
				closePending()
				a.emit(Event{Type: "retry", SessionID: sessionID, Output: "recovering local inference"})
				if ncw != nil {
					ncw.EnsureNewline()
				}
				return a.pauseRun(ctx, writerToUse, loader, sessionID, theme, failures)
			}
			if nostop && runConfig.Nostop.PauseAfter(iter) {
				return a.pauseRun(ctx, writerToUse, loader, sessionID, theme, 0)
			}
			return nil
		},
	}
	outcome, err := run.Execute(ctx, run.Policy{MaxSteps: maxSteps, AdaptiveSteps: runConfig.AdaptiveSteps, Continuous: nostop, RecoveryAttempts: run.DefaultRecoveryAttempts}, driver)
	result.Status, result.Turns = outcome.Status, outcome.Steps
	runErr = err
	if err != nil {
		sink.Append(db.Message{Role: "error", ContextKind: "task_state", Content: "Task execution stopped: " + string(outcome.Status), TaskState: run.EndTask(ctx, outcome.Status)})
		closePending()
		if loader != nil {
			loader.Stop()
		}
		if !errors.Is(err, run.ErrBlocked) {
			var errorWriter io.Writer = writerToUse
			if ncw != nil {
				errorWriter = ncw
			}
			a.renderTurnError(writerToUse, errorWriter, sink, err, ctx.Err(), isNonInteractive, theme)
		}
	}
	return result, runErr
}

type turnInferParams struct {
	messages              *[]db.Message
	sessionID             string
	prompt                string
	runConfig             *config.Config
	allowlist             []string
	loader                *turnLoader
	timer                 *TimingRecorder
	writerToUse           io.Writer
	rawW                  io.Writer
	isNonInteractive      bool
	globalPromptTokensEst int
	effectiveLimit        int
	liveTheme             func() style.UITheme
}

type turnInferResult struct {
	ncw              *NewlineCounterWriter
	sr               StreamRenderer
	batch            *ToolBatch
	toolStream       *toolStreamSequencer
	lastStreamTokens int
	msg              *db.Message
}

func (a *Agent) runTurnInfer(ctx context.Context, iter int, p turnInferParams) (turnInferResult, error) {
	var out turnInferResult
	if p.loader != nil {
		p.loader.ShowDots()
	}
	a.MessagesMu.RLock()
	requestMessages := message.CloneAll(*p.messages)
	a.MessagesMu.RUnlock()
	a.DebugLogLLMRequest(ctx, p.sessionID, iter, p.runConfig.Model, p.runConfig.Endpoint, requestMessages, p.allowlist)

	chunkChan := make(chan StreamChunk, 200)
	type streamResult struct {
		msg *db.Message
		err error
	}
	resChan := make(chan streamResult, 1)

	p.timer.Time("llm", "start")
	go func() {
		msg, err := a.StreamChatCompletions(ctx, requestMessages, p.allowlist, chunkChan)
		close(chunkChan)
		resChan <- streamResult{msg: msg, err: err}
	}()

	streamBuf := new(bytes.Buffer)
	a.CurrentStreamMu.Lock()
	a.CurrentStreamBuffer = streamBuf
	a.CurrentStreamMu.Unlock()

	streamCapture := &lockedStreamBuffer{mu: &a.CurrentStreamMu, buf: streamBuf}
	teeWriter := &CustomTeeWriter{screen: p.writerToUse, buffer: streamCapture}
	out.ncw = &NewlineCounterWriter{Writer: teeWriter}
	a.SetCurrentWriter(out.ncw)
	out.sr = a.NewTurnStreamRenderer(out.ncw, p.liveTheme(), "loop", p.prompt)
	if replay, ok := out.sr.(interface {
		ReplayActiveTurn(io.Writer, bool, style.UITheme)
	}); ok {
		a.CurrentStreamMu.Lock()
		a.CurrentStreamReplay = replay.ReplayActiveTurn
		// Semantic replay already owns the source. Retaining terminal
		// bytes duplicates it and keeps later command output resident too.
		streamCapture.buf = nil
		a.CurrentStreamBuffer = nil
		a.CurrentStreamMu.Unlock()
	}

	priorCompletionTokens := a.GetSessionTotalCompletionTokens(requestMessages)
	priorCost, priorCostKnown := a.CalculateSessionCost(requestMessages)
	activeProvider := ""
	if cfg := a.configForRun(ctx); cfg != nil {
		activeProvider = cfg.ActiveProvider
	}
	estLiveCacheRead := a.estimateLivePromptCacheRead(requestMessages, p.allowlist, p.globalPromptTokensEst, activeProvider, a.LiveSettings().Model)

	updateStreamStatus := func(generating bool, liveTokens int, tps float64) {
		if a.UI != nil && !p.isNonInteractive {
			live := a.LiveSettings()
			if updater, ok := a.UI.(SessionCostUpdater); ok {
				liveCost, liveKnown := priorCost, priorCostKnown
				if pricing := a.PricingForModel(activeProvider, live.Model); pricing != nil {
					liveKnown = true
					if p.globalPromptTokensEst > 0 || liveTokens > 0 {
						cacheRead := 0
						if pricing.CacheRead != nil {
							cacheRead = estLiveCacheRead
						}
						if delta := pricing.Cost(p.globalPromptTokensEst, liveTokens, cacheRead, 0); delta != nil {
							liveCost += *delta
						}
					}
				}
				updater.UpdateSessionCost(liveCost, liveKnown)
			}
			a.UI.UpdateStatus(live.Model, p.globalPromptTokensEst, priorCompletionTokens+liveTokens, liveTokens, a.CompactionLimit(p.effectiveLimit), generating, tps, a.CountActiveTasks(), live.ShowTokens, true)
			a.UI.DrawStatusBar(p.rawW, p.liveTheme())
		}
	}

	updateStreamStatus(true, 0, 0)

	// Stream each tool call in index order while keeping interleaved
	// argument fragments from different files separate.
	out.batch = NewToolBatch(func(update ToolLifecycleEvent) {
		if presenter, ok := out.sr.(interface{ ObserveToolLifecycle(ToolLifecycleEvent) }); ok {
			presenter.ObserveToolLifecycle(update)
		}
		a.emit(Event{Type: "tool_lifecycle", SessionID: p.sessionID, Data: update})
	})
	out.toolStream = a.setupTurnToolStream(out.sr, p.loader, out.batch)
	liveTokens, liveGenStart := a.consumeTurnChunks(ctx, chunkChan, p.sessionID, p.loader, out.sr, out.toolStream, func(tokens int, tps float64) {
		updateStreamStatus(true, tokens, tps)
	})
	out.lastStreamTokens = liveTokens
	p.timer.Time("llm", "end")

	// Detach streaming progress before Finish/Replay so neither finalization
	// nor deferred execution replays can resurrect a stale "streaming <tool>" label.
	out.toolStream.SetProgressCallback(nil)
	out.toolStream.Finish()
	if presenter, ok := out.sr.(interface{ EndLiveToolContent() }); ok {
		presenter.EndLiveToolContent()
	}
	out.sr.Flush()
	if p.loader != nil {
		p.loader.ShowDots()
	}
	// Handle a toggle received with the last provider chunk before
	// the live stream snapshot is released.
	a.refreshStreamPresentation(out.sr)
	updateStreamStatus(false, liveTokens, CalcStreamTPS(liveTokens, liveGenStart, time.Now()))

	a.CurrentStreamMu.Lock()
	streamCapture.buf = nil
	a.CurrentStreamBuffer = nil
	a.CurrentStreamReplay = nil
	a.CurrentStreamMu.Unlock()

	res := <-resChan
	out.msg = res.msg
	return out, res.err
}

func (a *Agent) postTurnStatusSync(messages *[]db.Message, allowlist []string, assistantMsg *db.Message, lastStreamTokens int, rawW io.Writer, isNonInteractive bool, liveTheme func() style.UITheme) func() {
	// Compaction is performed immediately before the next inference, when
	// another model call is actually necessary. A final answer must not
	// trigger a separate summarization request.
	a.MessagesMu.RLock()
	postRecordSnapshot := append([]db.Message(nil), (*messages)...)
	a.MessagesMu.RUnlock()
	globalPromptTokens, _, postPromptEstimated := a.GetGlobalTokenUsage(postRecordSnapshot, allowlist)
	postEffectiveLimit := a.GetEffectiveContextLimit(globalPromptTokens)
	globalCompletionTokens := a.GetSessionTotalCompletionTokens(postRecordSnapshot)
	postCurrentCompletion := 0
	if !postPromptEstimated {
		postCurrentCompletion = assistantMsg.CompletionTokens
	}

	var finalTps float64
	if dur := a.LastGenerationDuration(); dur > 0 {
		turnTokens := assistantMsg.CompletionTokens
		if turnTokens <= 0 {
			turnTokens = lastStreamTokens
		}
		finalTps = float64(turnTokens) / dur.Seconds()
	}

	return func() {
		if a.UI != nil && !isNonInteractive {
			live := a.LiveSettings()
			if updater, ok := a.UI.(SessionCostUpdater); ok {
				postCost, postKnown := a.CalculateSessionCost(postRecordSnapshot)
				updater.UpdateSessionCost(postCost, postKnown)
			}
			a.UI.UpdateStatus(live.Model, globalPromptTokens, globalCompletionTokens, postCurrentCompletion, a.CompactionLimit(postEffectiveLimit), false, finalTps, a.CountActiveTasks(), live.ShowTokens, postPromptEstimated)
			a.UI.DrawStatusBar(rawW, liveTheme())
		}
	}
}
