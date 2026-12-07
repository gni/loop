package swarm

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"loop/pkg/agent"
	"loop/pkg/agent/run"
	"loop/pkg/agent/tool"
	"loop/pkg/config"
	"loop/pkg/db"
	"loop/pkg/ui/style"
)

func (ma *MultiAgent) streamBufferView() io.Writer {
	return &streamBufferWriter{ma: ma}
}

type lockedSwarmWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (lw *lockedSwarmWriter) Write(p []byte) (int, error) {
	if lw == nil || lw.w == nil {
		return len(p), nil
	}
	if lw.mu != nil {
		lw.mu.Lock()
		defer lw.mu.Unlock()
	}
	return lw.w.Write(p)
}

func (lw *lockedSwarmWriter) Unwrap() io.Writer {
	if lw == nil {
		return nil
	}
	return lw.w
}

func (ma *MultiAgent) resolveWriter(fallback io.Writer) io.Writer {
	w := fallback
	if ma != nil && ma.BaseAgent != nil {
		if cw := ma.BaseAgent.CurrentWriter(); cw != nil {
			w = cw
		}
	}
	if w == nil {
		return nil
	}
	if _, already := w.(*lockedSwarmWriter); already {
		return w
	}
	if ma != nil && ma.Manager != nil {
		return &lockedSwarmWriter{mu: &ma.Manager.writeMu, w: w}
	}
	return w
}

func (ma *MultiAgent) setActiveTurn(ctx context.Context, cancel context.CancelFunc, started time.Time) {
	ma.HistoryMu.Lock()
	ma.ActiveContext = ctx
	ma.ActiveCancel = cancel
	ma.ActiveStarted = started
	ma.HistoryMu.Unlock()
}

type streamBufferWriter struct{ ma *MultiAgent }

func (s *streamBufferWriter) Write(p []byte) (int, error) {
	s.ma.StreamBufferMu.Lock()
	defer s.ma.StreamBufferMu.Unlock()
	if s.ma.StreamBuffer == nil {
		return len(p), nil
	}
	return s.ma.StreamBuffer.Write(p)
}

func latestUserPrompt(history []db.Message) string {
	for i := len(history) - 1; i >= 0; i-- {
		if history[i].IsUserInput() {
			return history[i].Content
		}
	}
	return ""
}

func (ma *MultiAgent) recordTaskAndAgentState(taskID, taskStatus, agentStatus, response string, taskErr error) error {
	if ma.Manager == nil {
		return nil
	}
	if taskID != "" {
		ma.supervisor.UpdateTaskStatus(taskID, taskStatus, response, taskErr)
	}
	if err := ma.Manager.SaveAgentState(ma, agentStatus); err != nil {
		return fmt.Errorf("persist subagent %q status %q: %w", ma.Name, agentStatus, err)
	}
	return nil
}

func (ma *MultiAgent) publishOutput(msg db.Message) {
	if ma == nil || ma.Output == nil {
		return
	}
	for range 2 {
		select {
		case ma.Output <- msg:
			return
		default:
			select {
			case <-ma.Output:
			default:
				return
			}
		}
	}
}

func closeTaskDone(ch chan struct{}) {
	if ch != nil {
		close(ch)
	}
}

func (ma *MultiAgent) Start(w io.Writer, theme style.UITheme) {
	ma.persistenceMu.Lock()
	if ma.stopped || ma.started {
		ma.persistenceMu.Unlock()
		return
	}
	ma.started = true
	ma.loopWG.Add(1)
	ma.persistenceMu.Unlock()

	go func() {
		defer ma.loopWG.Done()
		nameStyle := style.NewStyle().Foreground(theme.Highlight).Bold(true)
		errStyle := style.NewStyle().Foreground(theme.Error).Bold(true)

		for {
			select {
			case <-ma.Context.Done():
				return
			case msg, ok := <-ma.Input:
				if !ok || ma.Context.Err() != nil {
					return
				}
				ma.processInputMessage(msg, w, theme, nameStyle, errStyle)
			}
		}
	}()
}

func (ma *MultiAgent) processInputMessage(msg db.Message, w io.Writer, theme style.UITheme, nameStyle, errStyle style.Style) {
	ma.HistoryMu.Lock()
	req := ma.requests[msg.ToolCallID]
	delete(ma.requests, msg.ToolCallID)
	ma.HistoryMu.Unlock()
	defer closeTaskDone(req.done)

	requestCtx := req.ctx
	if requestCtx != nil && requestCtx.Err() != nil {
		ma.supervisor.UpdateTaskStatus(msg.ToolCallID, "failed", "", requestCtx.Err())
		return
	}

	ma.HistoryMu.Lock()
	ma.History = append(ma.History, msg)
	ma.HistoryMu.Unlock()

	if msg.Role != "user" {
		return
	}
	taskID := msg.ToolCallID
	startErr := ma.recordTaskAndAgentState(taskID, "running", "running", "", nil)

	writer := ma.resolveWriter(w)
	if ma.Context.Err() == nil {
		fmt.Fprintf(writer, "\n[%s] received task from %s: %s\n",
			nameStyle.Render(ma.Name),
			msg.Name,
			msg.Content,
		)
	}

	turnCtx, turnCancel := context.WithCancel(run.WithInheritedInstructions(ma.Context, msg.InheritedInstructions))
	stopRequest := func() bool { return false }
	if requestCtx != nil {
		stopRequest = context.AfterFunc(requestCtx, turnCancel)
	}
	ma.setActiveTurn(turnCtx, turnCancel, time.Now())

	var response db.Message
	err := startErr
	if err == nil {
		response, err = ma.executeLoop(turnCtx, writer, theme)
	}
	if ma.Manager != nil && taskID != "" {
		ma.supervisor.UpdateTaskAssessment(taskID, response.TaskState)
	}

	turnCancel()
	stopRequest()
	ma.setActiveTurn(nil, nil, time.Time{})

	if err != nil {
		if saveErr := ma.recordTaskAndAgentState(taskID, "failed", "failed", "", err); saveErr != nil {
			err = errors.Join(err, saveErr)
		}

		if ma.Context.Err() == nil && (errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, context.Canceled)) {
			label := "error"
			if errors.Is(err, context.DeadlineExceeded) {
				label = "timed out"
			}
			fmt.Fprintf(writer, "\n%s [%s] %s: %v\n",
				errStyle.Render("!"),
				nameStyle.Render(ma.Name),
				label,
				err,
			)
		}

		ma.publishOutput(db.Message{Role: "assistant", Name: ma.Name, Content: fmt.Sprintf("Error: %v", err)})
		return
	}

	parentResult := response.Content
	if response.TaskState != nil {
		parentResult = fmt.Sprintf("[Subagent task outcome: %s; %s assessment]\n%s\n\n%s", response.TaskState.Status, response.TaskState.Source, response.TaskState.Summary, parentResult)
	}
	if saveErr := ma.recordTaskAndAgentState(taskID, "completed", "idle", parentResult, nil); saveErr != nil {
		if ma.Manager != nil && taskID != "" {
			ma.supervisor.UpdateTaskStatus(taskID, "failed", "", saveErr)
		}
		response = db.Message{Role: "assistant", Name: ma.Name, Content: fmt.Sprintf("Error: %v", saveErr)}
	}

	ma.publishOutput(response)
}

func (ma *MultiAgent) executeLoop(ctx context.Context, w io.Writer, theme style.UITheme) (response db.Message, runErr error) {
	if ma.BaseAgent == nil {
		return db.Message{}, fmt.Errorf("subagent has no runtime")
	}
	ctx = run.WithPlan(ctx, ma.GetTodos)
	ctx = run.WithObjective(ctx, latestUserPrompt(newSwarmSink(ma).Messages()))
	ctx = run.WithTask(ctx, db.NewUUID(), run.Objective(ctx))
	ctx, runConfig, err := ma.BaseAgent.SnapshotRun(ctx)
	if err != nil {
		return db.Message{}, err
	}
	if runConfig == nil {
		return db.Message{}, fmt.Errorf("configuration is unavailable")
	}
	if _, cancel, started, ok := ma.activeTurn(); ok {
		ma.setActiveTurn(ctx, cancel, started)
	}
	writer := ma.resolveWriter(w)
	rawW := agent.UnwrapWriter(writer)

	maxSteps := 30
	var guidedMode, allowApproval, runHooks bool
	if ma.BaseAgent != nil {
		guidedMode = ma.BaseAgent.IsGuidedMode()
		runHooks = true
		if runConfig != nil {
			if runConfig.MaxReasoningSteps > 0 {
				maxSteps = runConfig.MaxReasoningSteps
			}
			allowApproval = guidedMode
		}
	}
	if ma.parent() != nil {
		guidedMode = false
		allowApproval = false
	}

	engine := agent.NewTurnEngine(ma.BaseAgent, agent.EnginePolicy{
		AgentName:     ma.Name,
		Config:        runConfig,
		ToolAllowlist: ma.GetToolAllowlist,
		AllowApproval: allowApproval,
		RunHooks:      runHooks,
		GuidedMode:    guidedMode,
		SessionKey:    "subagent:" + ma.Name,
		ShowRecapLine: ma.parent() == nil,
		ExecContext: func() tool.AgentContext {
			return &multiAgentContext{AgentContext: ma.BaseAgent, ma: ma}
		},
	})
	sink := newSwarmSink(ma)
	defer func() {
		if err := sink.Err(); err != nil {
			runErr = errors.Join(runErr, err)
		}
	}()
	renderedAgentName := style.NewStyle().Foreground(theme.Highlight).Bold(true).Render(ma.Name)

	var (
		ncw                   *agent.NewlineCounterWriter
		sr                    agent.StreamRenderer
		toolStream            *agent.ToolStreamSequencer
		lastUserPrompt        string
		responseHeaderStarted bool
		generationDuration    time.Duration
	)
	outcome, err := run.Execute(ctx, run.Policy{MaxSteps: maxSteps, AdaptiveSteps: runConfig.AdaptiveSteps, MaxTokens: runConfig.SubagentTokenBudget, RecoveryAttempts: run.DefaultRecoveryAttempts}, run.Driver{
		Observe: ma.BaseAgent.RunObserver("subagent:" + ma.Name),
		Prepare: func(ctx context.Context, iter int) error {
			if err := sink.Err(); err != nil {
				return err
			}
			engine.BeginTurn()
			compacted, err := ma.compressIfNeeded(ctx, writer, theme, engine)
			if err != nil {
				return err
			}
			if compacted {
				engine.HistoryCompacted()
			}
			if engine.ShouldRecap() {
				msgs := sink.Messages()
				allowlist := ma.GetToolAllowlist()
				promptTokens, _ := ma.BaseAgent.GetGlobalTokens(msgs, allowlist)
				totalCompletion := ma.BaseAgent.GetSessionTotalCompletionTokens(msgs)
				effectiveLimit := ma.BaseAgent.GetEffectiveContextLimit(promptTokens)
				engine.MaybeRecap(sink, promptTokens, totalCompletion, effectiveLimit, writer, theme)
			}
			ma.HistoryMu.Lock()
			needsPrompt := len(ma.History) > 0 && ma.History[0].Role == "system" && ma.History[0].Content == ""
			ma.HistoryMu.Unlock()
			if needsPrompt {
				currentPrompt := ma.GetSystemPrompt()
				ma.HistoryMu.Lock()
				if len(ma.History) > 0 && ma.History[0].Role == "system" && ma.History[0].Content == "" {
					ma.History[0].Content = currentPrompt
				}
				ma.HistoryMu.Unlock()
			}
			return sink.Err()
		},
		Infer: func(ctx context.Context, iter int) (*db.Message, error) {
			historyCopy := sink.Messages()
			allowlist := ma.GetToolAllowlist()
			if ma.BaseAgent != nil {
				toolsForLog := ma.BaseAgent.Registry.GetAvailableTools(allowlist)
				ma.BaseAgent.DebugLogLLMRequest("subagent:"+ma.Name, iter, runConfig.Model, runConfig.Endpoint, historyCopy, toolsForLog)
			}

			chunkChan := make(chan agent.StreamChunk, 100)
			type completionResult struct {
				msg      *db.Message
				duration time.Duration
				dropped  int64
				err      error
			}
			resChan := make(chan completionResult, 1)

			go func() {
				msg, dur, dropped, err := ma.BaseAgent.StreamChatCompletionsIsolated(ctx, historyCopy, allowlist, chunkChan)
				close(chunkChan)
				resChan <- completionResult{msg: msg, duration: dur, dropped: dropped, err: err}
			}()

			ma.StreamBufferMu.Lock()
			ma.StreamBuffer = new(bytes.Buffer)
			ma.StreamBufferMu.Unlock()
			teeW := agent.NewCustomTeeWriter(writer, ma.streamBufferView())

			lastUserPrompt = latestUserPrompt(historyCopy)
			ncw = agent.NewNewlineCounterWriter(teeW)
			enableThinking := ma.BaseAgent != nil && ma.BaseAgent.ShouldShowThinking()
			if ma.BaseAgent != nil {
				sr = ma.BaseAgent.NewTurnStreamRenderer(ncw, theme, ma.Name, lastUserPrompt)
			} else {
				sr = agent.NewFallbackStreamRenderer(ncw)
				sr.SetPrompt(lastUserPrompt)
			}

			echoFilter := agent.NewPromptEchoFilter(lastUserPrompt)
			toolStream = agent.NewToolStreamSequencer(sr, true)
			toolStream.DeferFollowingCalls()
			if presenter, ok := sr.(interface{ SetSequentialToolResults(bool) }); ok {
				presenter.SetSequentialToolResults(true)
			}
			var endLiveTool func()
			if presenter, ok := sr.(interface {
				ShowLiveToolContent(int, string, string, string)
				EndLiveToolContent()
			}); ok {
				toolStream.PreviewOnly()
				toolStream.SetLiveContentCallback(func(index int, name, path, delta string) {
					if ma.BaseAgent != nil {
						live := ma.BaseAgent.LiveSettings()
						if view, ok := sr.(agent.LiveCollapsePresenter); ok {
							view.SetLiveCollapse(live.CollapseResults)
						}
						if (name == "write" || name == "edit") && !live.StreamWrites {
							delta = ""
						}
					}
					presenter.ShowLiveToolContent(index, name, path, delta)
				})
				if ma.BaseAgent != nil {
					toolStream.SetEditDiffPreview(func(name, arguments string) string {
						return agent.PreviewToolDiff(ma.BaseAgent, name, arguments)
					})
				}
				toolStream.SetOnReady(func(_ int, _, _ string) {
					presenter.EndLiveToolContent()
				})
				endLiveTool = presenter.EndLiveToolContent
			}

			responseHeaderStarted = false
			var subagentStreamChars, subagentCompletionTokens int
			var subagentGenStart, lastDraw time.Time
			subagentCtxLimit := agent.CompactionLimit(config.DefaultContextWindowLimit)
			if ma.BaseAgent != nil {
				estimatedPrompt, _ := ma.BaseAgent.GetGlobalTokens(historyCopy, allowlist)
				subagentCtxLimit = ma.BaseAgent.GetStatusContextLimit(estimatedPrompt)
			}

			startResponseHeader := func() {
				if !responseHeaderStarted {
					fmt.Fprintf(ncw, "\n[%s] response: ", renderedAgentName)
					responseHeaderStarted = true
				}
			}

			updateSubagentStatus := func(generating bool, tps float64, tokens int) {
				activeSelected := ma.Manager == nil || ma.Manager.CurrentActiveAgent() == ma || (ma.parent() == nil && ma.Manager.CurrentActiveAgent() == nil)
				if activeSelected && ma.BaseAgent != nil && ma.BaseAgent.UI != nil {
					live := ma.BaseAgent.LiveSettings()
					ma.BaseAgent.UI.UpdateStatus(live.Model, -1, -1, tokens, subagentCtxLimit, generating, tps, ma.BaseAgent.CountActiveTasks(), live.ShowTokens)
					ma.BaseAgent.UI.DrawStatusBar(rawW, theme)
				}
			}

			for chunk := range chunkChan {
				if subagentGenStart.IsZero() {
					subagentGenStart = time.Now()
					lastDraw = subagentGenStart
				}

				switch chunk.Type {
				case "reasoning":
					subagentStreamChars += len(chunk.Content)
					subagentCompletionTokens = agent.DisplayTokensFromChars(subagentStreamChars)
					if enableThinking {
						if cleaned := echoFilter.Write(chunk.Content); cleaned != "" {
							startResponseHeader()
							sr.WriteReasoning(cleaned)
						}
					}
				case "text":
					subagentStreamChars += len(chunk.Content)
					subagentCompletionTokens = agent.DisplayTokensFromChars(subagentStreamChars)
					startResponseHeader()
					sr.Write(chunk.Content)
				case "tool_name":
					subagentStreamChars += len(chunk.Content)
					subagentCompletionTokens = agent.DisplayTokensFromChars(subagentStreamChars)
					toolStream.Feed(chunk)
				case "tool_call":
					subagentStreamChars += len(chunk.Content)
					subagentCompletionTokens = agent.DisplayTokensFromChars(subagentStreamChars)
					toolStream.Feed(chunk)
				default:
					startResponseHeader()
				}

				if now := time.Now(); now.Sub(lastDraw) >= 100*time.Millisecond {
					updateSubagentStatus(true, agent.CalcStreamTPS(subagentCompletionTokens, subagentGenStart, now), subagentCompletionTokens)
					lastDraw = now
				}
			}

			completion := <-resChan

			if completion.dropped > 0 && ma.BaseAgent != nil && ma.BaseAgent.UI != nil {
				fmt.Fprintf(ncw, "\n[%s] output truncated: %d stream chunk(s) could not be delivered\n",
					style.NewStyle().Foreground(theme.Error).Bold(true).Render(ma.Name), completion.dropped)
			}

			if pending := echoFilter.Flush(); pending != "" && enableThinking && !responseHeaderStarted {
				startResponseHeader()
				sr.WriteReasoning(pending)
			}
			toolStream.Finish()
			if endLiveTool != nil {
				endLiveTool()
			}
			sr.Flush()

			assistantMsg := completion.msg
			if assistantMsg != nil && assistantMsg.CompletionTokens > 0 {
				subagentCompletionTokens = assistantMsg.CompletionTokens
			}

			if !subagentGenStart.IsZero() {
				updateSubagentStatus(false, agent.CalcStreamTPS(subagentCompletionTokens, subagentGenStart, time.Now()), subagentCompletionTokens)
			}

			ma.StreamBufferMu.Lock()
			ma.StreamBuffer = nil
			ma.StreamBufferMu.Unlock()

			generationDuration = completion.duration
			return completion.msg, completion.err
		},
		Record: func(ctx context.Context, iter int, assistantMsg *db.Message) error {
			if lastUserPrompt != "" && assistantMsg.ReasoningContent != "" {
				assistantMsg.ReasoningContent = agent.StripEchoedPrompt(assistantMsg.ReasoningContent, lastUserPrompt)
			}
			if toolStream != nil {
				toolStream.Reconcile(assistantMsg.ToolCalls)
			}
			assistantMsg.ReasoningDuration = sr.GetReasoningDuration()

			if ma.BaseAgent != nil {
				ma.BaseAgent.DebugLogLLMResponse("subagent:"+ma.Name, iter, assistantMsg, generationDuration)
			}

			sink.Append(*assistantMsg)
			return sink.Err()
		},
		Complete: func(ctx context.Context, iter int, assistantMsg *db.Message) error {
			if !responseHeaderStarted {
				fmt.Fprintf(ncw, "\n[%s] response: %s\n", renderedAgentName, assistantMsg.Content)
			} else {
				fmt.Fprintln(ncw)
			}
			return nil
		},
		CompletionReminder: func(ctx context.Context, iter int, reminder string) error {
			sink.Append(db.Message{Role: "user", ContextKind: "runtime", Content: reminder})
			return sink.Err()
		},
		Execute: func(ctx context.Context, iter int, assistantMsg *db.Message) error {
			ncw.EnsureNewline()
			if toolStream != nil {
				engine.SetBeforeToolCall(toolStream.ReplayCall)
			} else {
				engine.SetBeforeToolCall(nil)
			}
			halted, aborted := engine.ExecuteToolCalls(ctx, assistantMsg, sink, sr, nil, ncw, theme, newSwarmRenderer(ma), func(tc db.ToolCall, output string, toolErr error) {
				ma.BaseAgent.DebugLogToolExecution("subagent:"+ma.Name, iter, tc.Function.Name, tc.Function.Arguments, output, toolErr, 0)
			})
			if err := sink.Err(); err != nil {
				return err
			}
			if halted || aborted {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return run.ErrBlocked
			}
			return nil
		},
		Compact: func(ctx context.Context) error {
			compacted, err := ma.compactHistory(ctx, writer, theme)
			if err != nil {
				return err
			}
			if !compacted {
				return fmt.Errorf("unable to compact subagent conversation history further")
			}
			engine.HistoryCompacted()
			return nil
		},
		IsContextOverflow: agent.IsContextOverflow,
		IsRecoverable:     agent.IsRecoverableInferenceError,
		Interrupted: func(ctx context.Context, iter int, msg *db.Message, err error) error {
			if msg != nil && (msg.Content != "" || msg.ReasoningContent != "") {
				partial := *msg
				partial.ToolCalls = nil
				partial.StopReason = "interrupted"
				sink.Append(partial)
			}
			return sink.Err()
		},
	})
	if err != nil {
		state := run.EndTask(ctx, outcome.Status)
		sink.Append(db.Message{Role: "error", ContextKind: "task_state", Content: "Task execution stopped: " + string(outcome.Status), TaskState: state})
		return db.Message{TaskState: state}, err
	}
	if outcome.Message == nil {
		return db.Message{}, agent.ErrEmptyResponse
	}
	return *outcome.Message, nil
}
