package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"loop/pkg/agent/run"
	"loop/pkg/agent/tool"
	"loop/pkg/buildinfo"
	"loop/pkg/config"
	"loop/pkg/db"
	"loop/pkg/domain/model"
	transporthttp "loop/pkg/transport/http"
	transportllm "loop/pkg/transport/llm"
)

type OpenAICompatibleProvider struct {
	ResolveCredential          func(context.Context) (string, error)
	SessionModels              func(provider, endpoint string) []model.Model
	Config                     *config.Config
	HTTPClient                 *http.Client
	ThinkingSupported          bool
	ThinkingSupportChecked     bool
	ProbedCapabilities         config.ChatCapabilities
	PreserveReasoningSupported bool
	ProbedVisionKnown          bool
	ProbedVisionSupported      bool
	ProbedEfforts              map[string]bool
	DetectedContextLimit       int
	ContextLimitChecked        bool
	ContextLimitMu             sync.RWMutex

	thinkingMu            sync.Mutex
	streamOptionsDisabled bool
	probeMu               sync.Mutex
	tokenCounterMu        sync.Mutex
	tokenCounter          *requestTokenCounter
	contextBudgetMu       sync.RWMutex
	contextBudget         *ContextBudget
	ChunkDropObserver     ChunkDropObserver
	OnWireRequest         func(WireExchange) int
	OnWireResponse        func(id int, statusCode int, duration time.Duration, err error, errorBody string, msg *db.Message)
	// PostFinishGrace bounds how long a stream waits for trailing usage chunks
	// or [DONE] after finish_reason has already arrived. Defaults to 5s.
	PostFinishGrace time.Duration
}

const defaultPostFinishStreamGrace = 5 * time.Second

func (p *OpenAICompatibleProvider) postFinishGrace() time.Duration {
	if p != nil && p.PostFinishGrace > 0 {
		return p.PostFinishGrace
	}
	return defaultPostFinishStreamGrace
}

func (p *OpenAICompatibleProvider) chunkDropObserver(ctx context.Context) ChunkDropObserver {
	if ctx != nil {
		if obs, ok := ctx.Value(contextKeyChunkDropObserver).(ChunkDropObserver); ok && obs != nil {
			return obs
		}
	}
	return p.ChunkDropObserver
}

func (p *OpenAICompatibleProvider) activeProviderAuthStatus() error {
	if p.Config == nil {
		return fmt.Errorf("provider config is nil")
	}
	if p.Config.ActiveProvider != "" && p.Config.Providers != nil {
		if prof, ok := p.Config.Providers[p.Config.ActiveProvider]; ok {
			return prof.AuthStatus()
		}
	}
	return nil
}

func (p *OpenAICompatibleProvider) ThinkingEnabled() bool {
	p.thinkingMu.Lock()
	defer p.thinkingMu.Unlock()
	return p.ThinkingSupported
}

func (p *OpenAICompatibleProvider) ThinkingProbeChecked() bool {
	p.thinkingMu.Lock()
	defer p.thinkingMu.Unlock()
	return p.ThinkingSupportChecked
}

func (p *OpenAICompatibleProvider) ResetThinkingCapabilities() {
	p.thinkingMu.Lock()
	p.ThinkingSupported = false
	p.ThinkingSupportChecked = false
	p.ProbedCapabilities = config.ChatCapabilities{}
	p.PreserveReasoningSupported = false
	p.ProbedVisionKnown = false
	p.ProbedVisionSupported = false
	p.ProbedEfforts = nil
	p.streamOptionsDisabled = false
	p.thinkingMu.Unlock()
}

func (p *OpenAICompatibleProvider) streamOptionsUnsupported() bool {
	if p == nil {
		return false
	}
	p.thinkingMu.Lock()
	defer p.thinkingMu.Unlock()
	return p.streamOptionsDisabled
}

func (p *OpenAICompatibleProvider) markStreamOptionsUnsupported() {
	if p == nil {
		return
	}
	p.thinkingMu.Lock()
	p.streamOptionsDisabled = true
	p.thinkingMu.Unlock()
}

func isStreamOptionsRejectedError(err error) bool {
	var statusErr *transporthttp.StatusError
	if !errors.As(err, &statusErr) {
		return false
	}
	if statusErr.Code != http.StatusBadRequest && statusErr.Code != http.StatusUnprocessableEntity {
		return false
	}
	lower := strings.ToLower(statusErr.Body)
	return strings.Contains(lower, "stream_options") || strings.Contains(lower, "include_usage")
}

func (p *OpenAICompatibleProvider) ProbedChatCapabilities() config.ChatCapabilities {
	p.thinkingMu.Lock()
	defer p.thinkingMu.Unlock()
	return p.ProbedCapabilities
}

func (p *OpenAICompatibleProvider) PreserveReasoningEnabled() bool {
	if p == nil {
		return false
	}
	p.thinkingMu.Lock()
	defer p.thinkingMu.Unlock()
	return p.PreserveReasoningSupported
}

func (p *OpenAICompatibleProvider) ProbedVisionSupport() (supported bool, known bool) {
	if p == nil {
		return false, false
	}
	p.thinkingMu.Lock()
	defer p.thinkingMu.Unlock()
	return p.ProbedVisionSupported, p.ProbedVisionKnown
}

func (p *OpenAICompatibleProvider) wireReasoningEffort(effort string) string {
	switch effort {
	case "", "off", "none":
		return "none"
	}
	p.thinkingMu.Lock()
	efforts := p.ProbedEfforts
	p.thinkingMu.Unlock()
	if len(efforts) > 0 {
		if efforts[effort] {
			return effort
		}
		switch effort {
		case "max":
			if efforts["xhigh"] {
				return "xhigh"
			}
			return "high"
		case "xhigh":
			if efforts["max"] {
				return "max"
			}
			return "high"
		case "minimal":
			if efforts["low"] {
				return "low"
			}
		}
		return effort
	}
	// Without explicit template metadata, map "max" to "high" for strict
	// OpenAI chat-completions compatibility while passing standard levels through.
	if effort == "max" {
		return "high"
	}
	return effort
}

// startStreamWatchdogWithActiveIdle enforces initialTimeout until markActive is
// called (after HTTP 200 stream headers arrive), then switches to
// activeIdleTimeout on subsequent kicks so backends that buffer large native
// tool calls before emitting one final delta.tool_calls chunk do not time out
// prematurely.
func startStreamWatchdogWithActiveIdle(ctx context.Context, initialTimeout, activeIdleTimeout time.Duration) (context.Context, func(), func(), *atomic.Bool, func()) {
	streamCtx, cancelStream := context.WithCancel(ctx)
	var timedOut atomic.Bool
	var activeStream atomic.Bool
	activityChan := make(chan struct{}, 1)
	watchdogDone := make(chan struct{})

	if activeIdleTimeout < initialTimeout {
		activeIdleTimeout = initialTimeout
	}

	kick := func() {
		select {
		case activityChan <- struct{}{}:
		default:
		}
	}

	markActive := func() {
		activeStream.Store(true)
		kick()
	}

	if initialTimeout > 0 {
		go func() {
			timer := time.NewTimer(initialTimeout)
			defer timer.Stop()

			for {
				select {
				case <-watchdogDone:
					return
				case <-ctx.Done():
					return
				case <-activityChan:
					if !timer.Stop() {
						select {
						case <-timer.C:
						default:
						}
					}
					nextTimeout := initialTimeout
					if activeStream.Load() {
						nextTimeout = activeIdleTimeout
					}
					timer.Reset(nextTimeout)
				case <-timer.C:
					timedOut.Store(true)
					cancelStream()
					return
				}
			}
		}()
	}

	stop := func() {
		close(watchdogDone)
		cancelStream()
	}

	return streamCtx, kick, markActive, &timedOut, stop
}

func (p *OpenAICompatibleProvider) streamTimeouts(hasTools bool) (time.Duration, time.Duration) {
	timeoutDuration := p.streamTimeout()
	activeIdleTimeout := timeoutDuration
	// Backends that buffer large native tool calls or extended reasoning before
	// emitting deltas can experience long silent gaps after HTTP headers arrive.
	// Allow a bounded 3x idle grace once the stream is active when tools are
	// attached, without altering short test timeouts (<10s).
	if timeoutDuration >= 10*time.Second && hasTools {
		activeIdleTimeout = min(timeoutDuration*3, 10*time.Minute)
	}
	return timeoutDuration, activeIdleTimeout
}

func (p *OpenAICompatibleProvider) finishWireResponse(wireID, wireStatus int, started time.Time, err error, msg *db.Message) {
	if wireID <= 0 || p.OnWireResponse == nil {
		return
	}
	status, errBody := wireStatus, ""
	if status == 0 && err != nil {
		var statusErr *transporthttp.StatusError
		if errors.As(err, &statusErr) {
			status = statusErr.Code
			errBody = statusErr.Body
		}
	}
	p.OnWireResponse(wireID, status, time.Since(started), err, errBody, msg)
}

func (p *OpenAICompatibleProvider) doStreamPost(
	ctx, streamCtx context.Context,
	timedOut *atomic.Bool,
	api, endpoint string,
	body []byte,
) (*http.Response, int, error) {
	resilient := transporthttp.NewResilientClient(transporthttp.RetryConfig{
		MaxRetries: 3,
		BaseDelay:  time.Second,
		Client:     p.HTTPClient,
		BeforeAttempt: func(int) error {
			if err := p.checkContextOrTimeout(ctx, streamCtx, timedOut, "LLM request timed out after "); err != nil {
				return err
			}
			if err := run.RecordRequestAttempt(ctx); err != nil {
				return err
			}
			if counter, _ := ctx.Value(contextKeyHTTPAttempts).(*atomic.Int64); counter != nil {
				counter.Add(1)
			}
			return nil
		},
		DescribeError: func(err error) error {
			return fmt.Errorf("HTTP request failed: %w. Check your endpoint (%s)", err, transporthttp.RedactURL(p.Config.Endpoint))
		},
	})

	wireID := 0
	resp, err := resilient.DoWithRetry(streamCtx, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(streamCtx, "POST", endpoint, bytes.NewReader(body))
		if err != nil {
			return nil, fmt.Errorf("failed to create HTTP request: %w", err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "text/event-stream")
		req.Header.Set("loop", buildinfo.Version)
		if profile, ok := p.Config.Providers[p.Config.ActiveProvider]; ok {
			transporthttp.ApplyProviderHeaders(req.Header, profile.Headers)
		}
		transporthttp.ApplyProviderAuthHeaders(req.Header, api, p.requestKey(streamCtx))
		if wireID == 0 && p.OnWireRequest != nil {
			wireID = p.OnWireRequest(WireExchange{
				Timestamp: time.Now(),
				API:       api,
				Model:     p.Config.Model,
				Method:    "POST",
				URL:       transporthttp.RedactURL(endpoint),
				Headers:   redactWireHeaders(req.Header),
				Body:      body,
			})
		}
		return req, nil
	})
	if err != nil {
		if ctxErr := p.checkContextOrTimeout(ctx, streamCtx, timedOut, "LLM request timed out after "); ctxErr != nil {
			return nil, wireID, ctxErr
		}
		return nil, wireID, err
	}
	return resp, wireID, nil
}

func (p *OpenAICompatibleProvider) StreamChatCompletions(
	ctx context.Context,
	messages []db.Message,
	tools []tool.Tool,
	chunkChan chan<- StreamChunk,
) (result *db.Message, runErr error) {
	estimatedInput := 0
	if p == nil || p.Config == nil {
		return nil, fmt.Errorf("provider config is nil")
	}
	p.clearContextBudget()
	defer func() {
		runErr = classifyInferenceFailure(runErr)
		p.refreshContextAfterOverflow(ctx, runErr)
		if result != nil {
			if result.PromptTokens > 0 && estimatedInput > 0 {
				p.requestCounter().observe(result.PromptTokens, estimatedInput)
			}
			if runErr != nil {
				result.ToolCalls = nil
				result.ContentBlocks = nil
			}
			seen := make(map[string]bool, len(result.ToolCalls))
			for index := range result.ToolCalls {
				call := &result.ToolCalls[index]
				call.Function.Name = tool.NormalizeName(call.Function.Name)
				call.Function.Arguments = tool.CanonicalArguments(call.Function.Name, call.Function.Arguments)
				if call.ID == "" || seen[call.ID] {
					call.ID = "call_" + db.NewUUID()
				}
				seen[call.ID] = true
				call.Type = "function"
			}
			if p.Config != nil {
				result.Provider = p.Config.ActiveProvider
				result.Model = p.Config.Model
			}
			var pricing *model.Pricing
			if p.Config != nil {
				pricing = p.Config.PricingForModel(p.Config.ActiveProvider, p.Config.Model)
			}
			if pricing == nil {
				pricing = p.selectedModel().Pricing
			}
			if pricing != nil && result.PromptTokens+result.CompletionTokens+result.CacheReadTokens+result.CacheWriteTokens > 0 {
				result.Cost = pricing.Cost(result.PromptTokens, result.CompletionTokens, result.CacheReadTokens, result.CacheWriteTokens)
			}
		}
	}()
	if p.ResolveCredential != nil {
		key, err := p.ResolveCredential(ctx)
		if err != nil {
			return nil, err
		}
		ctx = context.WithValue(ctx, credentialContextKey{}, key)
	}
	if p.ResolveCredential == nil {
		if err := p.activeProviderAuthStatus(); err != nil {
			return nil, err
		}
	}
	if err := p.validateCapabilities(ctx, messages); err != nil {
		return nil, err
	}
	if p.api() != "chat-completions" {
		return p.streamNative(ctx, messages, tools, chunkChan)
	}

	requestStarted := time.Now()
	wireID, wireStatus := 0, 0
	defer func() { p.finishWireResponse(wireID, wireStatus, requestStarted, runErr, result) }()

	timeoutDuration, activeIdleTimeout := p.streamTimeouts(len(tools) > 0)
	streamCtx, kickTimer, markStreamActive, timedOut, stopWatchdog := startStreamWatchdogWithActiveIdle(ctx, timeoutDuration, activeIdleTimeout)
	defer stopWatchdog()

	url := completionURL(p.Config.Endpoint)
	if !p.ThinkingProbeChecked() {
		p.ProbeServerCapabilities(streamCtx)
		kickTimer()
	}

	var jsonData []byte
	var err error
	jsonData, estimatedInput, err = p.prepareChatCompletionRequestContext(streamCtx, messages, tools)
	if err != nil {
		return nil, err
	}

	resp, wireID, err := p.doStreamPost(ctx, streamCtx, timedOut, "chat-completions", url, jsonData)
	if err != nil && !p.streamOptionsUnsupported() && isStreamOptionsRejectedError(err) {
		p.markStreamOptionsUnsupported()
		if retryData, retryEst, prepErr := p.prepareChatCompletionRequestContext(streamCtx, messages, tools); prepErr == nil {
			jsonData, estimatedInput = retryData, retryEst
			resp, wireID, err = p.doStreamPost(ctx, streamCtx, timedOut, "chat-completions", url, jsonData)
		}
	}
	if err != nil {
		return nil, err
	}
	wireStatus = resp.StatusCode
	markStreamActive()
	defer resp.Body.Close()

	streamReader := transportllm.NewStreamReader(resp.Body)
	streamReader.OnActivity = kickTimer

	var textBuilder, cleanReasoningBuilder strings.Builder
	toolCallsMap := make(map[int]*db.ToolCall)
	argumentBuffers := make(toolArgumentBuffers)
	observer := p.chunkDropObserver(ctx)

	emitText := func(text string) {
		if text != "" {
			textBuilder.WriteString(text)
			emitChunkObserved(ctx, chunkChan, StreamChunk{Type: "text", Content: text}, observer)
		}
	}
	emitReasoning := func(text string) {
		if text != "" {
			cleanReasoningBuilder.WriteString(text)
			emitChunkObserved(ctx, chunkChan, StreamChunk{Type: "reasoning", Content: text}, observer)
		}
	}

	var promptTokens, completionTokens, cacheReadTokens, cacheWriteTokens int
	var generationStart time.Time
	var finishReason string

	thinkingFilter := transportllm.NewThinkingStreamFilter(emitText, emitReasoning)

	buildMessage := func() *db.Message {
		thinkingFilter.Flush()

		return &db.Message{
			Role:     "assistant",
			Provider: p.Config.ActiveProvider, Model: p.Config.Model, StopReason: finishReason,
			Content:          textBuilder.String(),
			ReasoningContent: cleanReasoningBuilder.String(),
			PromptTokens:     promptTokens,
			CompletionTokens: completionTokens,
			CacheReadTokens:  cacheReadTokens,
			CacheWriteTokens: cacheWriteTokens,
		}
	}

	postFinishCtx, cancelPostFinish := context.WithCancel(streamCtx)
	var postFinishTimer *time.Timer
	var postFinishTimedOut atomic.Bool
	defer func() {
		if postFinishTimer != nil {
			postFinishTimer.Stop()
		}
		cancelPostFinish()
	}()

	var budget responseBudget
	for {
		chunk, done, err := streamReader.ReadNextChunk(postFinishCtx)
		if err != nil {
			if ctx.Err() == nil && streamCtx.Err() == nil && postFinishTimedOut.Load() && finishReason != "" {
				break
			}
			if streamErr := p.checkContextOrTimeout(ctx, streamCtx, timedOut, "LLM stream timed out after "); streamErr != nil {
				return buildMessage(), streamErr
			}
			return buildMessage(), err
		}
		if done {
			break
		}
		if len(chunk.Error) > 0 && string(chunk.Error) != "null" {
			var upstream struct {
				Message string `json:"message"`
			}
			if json.Unmarshal(chunk.Error, &upstream) == nil && upstream.Message != "" {
				return buildMessage(), fmt.Errorf("model server returned a stream error: %s", transporthttp.RedactDiagnostic(upstream.Message))
			}
			return buildMessage(), fmt.Errorf("model server returned a stream error: %.512s", transporthttp.RedactDiagnostic(string(chunk.Error)))
		}

		if chunk.Usage != nil {
			// OpenAI/OpenRouter/xAI/vLLM report cached input in prompt_tokens_details.cached_tokens;
			// OpenAI Responses-compat proxies use input_tokens_details.cached_tokens;
			// DeepSeek uses prompt_cache_hit_tokens; Anthropic-compat uses cache_read_input_tokens.
			cacheReadTokens = max(cacheReadTokens, chunk.Usage.CacheReadTokens, chunk.Usage.PromptCacheHitTokens, chunk.Usage.CachedTokens, chunk.Usage.PromptTokensDetails.CachedTokens, chunk.Usage.InputTokensDetails.CachedTokens)
			cacheWriteTokens = max(cacheWriteTokens, chunk.Usage.CacheWriteTokens, chunk.Usage.PromptTokensDetails.CacheWriteTokens, chunk.Usage.PromptTokensDetails.CacheCreationTokens)
			in := max(chunk.Usage.PromptTokens, chunk.Usage.InputTokens)
			if chunk.Usage.PromptTokens == 0 && (chunk.Usage.CacheReadTokens > 0 || chunk.Usage.CacheWriteTokens > 0) {
				// Anthropic-style usage reports input_tokens exclusive of cache read/creation tokens.
				in = chunk.Usage.InputTokens + chunk.Usage.CacheReadTokens + chunk.Usage.CacheWriteTokens
			}
			if in > 0 {
				promptTokens = max(promptTokens, in)
			}
			if out := max(chunk.Usage.CompletionTokens, chunk.Usage.OutputTokens); out > 0 {
				completionTokens = max(completionTokens, out)
			}
		}
		if chunk.Timings != nil {
			if chunk.Timings.CacheN > 0 {
				cacheReadTokens = max(cacheReadTokens, chunk.Timings.CacheN)
			}
			if promptTokens == 0 && (chunk.Timings.PromptN > 0 || chunk.Timings.CacheN > 0) {
				promptTokens = chunk.Timings.PromptN + chunk.Timings.CacheN
			}
			if completionTokens == 0 && chunk.Timings.PredictedN > 0 {
				completionTokens = chunk.Timings.PredictedN
			}
		}

		if len(chunk.Choices) == 0 {
			continue
		}

		choice := chunk.Choices[0]
		if finishReason != "" {
			switch finishReason {
			case "length", "max_tokens", "content_filter":
				continue
			}
			if choice.Delta.Content != "" || choice.Delta.ReasoningContent != "" || len(choice.Delta.ToolCalls) > 0 ||
				choice.FinishReason != "" && choice.FinishReason != finishReason {
				return buildMessage(), fmt.Errorf("provider sent more output after finish reason %q: %w", finishReason, ErrIncompleteResponse)
			}
			continue
		}
		if err := budget.add(choice.Delta.Content, choice.Delta.ReasoningContent); err != nil {
			return buildMessage(), err
		}
		if choice.FinishReason != "" {
			finishReason = choice.FinishReason
			if postFinishTimer == nil {
				if grace := p.postFinishGrace(); grace > 0 {
					postFinishTimer = time.AfterFunc(grace, func() {
						postFinishTimedOut.Store(true)
						cancelPostFinish()
					})
				}
			}
		}
		if (choice.Delta.ReasoningContent != "" || choice.Delta.Content != "" || len(choice.Delta.ToolCalls) > 0) && generationStart.IsZero() {
			generationStart = time.Now()
		}

		if choice.Delta.ReasoningContent != "" {
			emitReasoning(choice.Delta.ReasoningContent)
		}
		if choice.Delta.Content != "" {
			thinkingFilter.Feed(choice.Delta.Content)
		}

		if len(choice.Delta.ToolCalls) > 0 {
			thinkingFilter.Flush()
			observer := p.chunkDropObserver(ctx)

			for _, tc := range choice.Delta.ToolCalls {
				if err := budget.add(tc.ID, tc.Function.Name, tc.Function.Arguments); err != nil {
					return buildMessage(), err
				}
				idx := -1
				if tc.Index != nil {
					idx = *tc.Index
				} else {
					if tc.ID != "" {
						for existingIdx, existingCall := range toolCallsMap {
							if existingCall.ID == tc.ID {
								idx = existingIdx
								break
							}
						}
					}
					if idx < 0 {
						if tc.ID != "" || (tc.Function.Name != "" && len(toolCallsMap) > 0) {
							idx = len(toolCallsMap)
							for _, exists := toolCallsMap[idx]; exists; _, exists = toolCallsMap[idx] {
								idx++
							}
						} else if len(toolCallsMap) > 0 {
							for existingIdx := range toolCallsMap {
								if existingIdx > idx {
									idx = existingIdx
								}
							}
						} else {
							idx = 0
						}
					}
				}
				if idx < 0 {
					return buildMessage(), fmt.Errorf("invalid tool call index %d", idx)
				}
				existing, ok := toolCallsMap[idx]
				if !ok {
					if len(toolCallsMap) >= maxResponseToolCalls {
						return buildMessage(), fmt.Errorf("provider response exceeds %d tool calls", maxResponseToolCalls)
					}
					newTC := tc
					newTC.Function.Arguments = ""
					if newTC.ID == "" {
						newTC.ID = fmt.Sprintf("call_%d_%s", idx, db.NewUUID()[:8])
					}
					toolCallsMap[idx] = &newTC
					existing = &newTC
				} else {
					if tc.ID != "" {
						existing.ID = tc.ID
					}
					if tc.Type != "" {
						existing.Type = tc.Type
					}
				}
				argumentBuffers.append(idx, tc.Function.Arguments)
				if tc.Function.Name != "" {
					tcName := tool.NormalizeName(tc.Function.Name)
					existing.Function.Name = tcName
					emitChunkObserved(ctx, chunkChan, StreamChunk{Type: "tool_name", Content: tcName, ToolCallIndex: idx}, observer)
				}
				if tc.Function.Arguments != "" {
					emitChunkObserved(ctx, chunkChan, StreamChunk{Type: "tool_call", Content: tc.Function.Arguments, ToolCallIndex: idx}, observer)
				}
			}
		}
	}

	if finishReason == "" && !streamReader.Complete {
		return buildMessage(), fmt.Errorf("provider stream ended before a completion marker: %w", ErrIncompleteResponse)
	}
	if finishReason == "length" || finishReason == "max_tokens" {
		return buildMessage(), fmt.Errorf("completion terminated with finish reason %q: %w", finishReason, ErrOutputTruncated)
	}
	if finishReason == "content_filter" {
		return buildMessage(), fmt.Errorf("completion terminated with finish reason %q; response is incomplete", finishReason)
	}

	assistantMsg := buildMessage()
	if len(toolCallsMap) > 0 {
		argumentBuffers.flush(toolCallsMap)
		if err := validateProviderCalls(toolCallsMap); err != nil {
			return assistantMsg, err
		}
		assistantMsg.ToolCalls = orderedToolCalls(toolCallsMap)
	}
	if !hasUsableAssistantResponse(assistantMsg) {
		return assistantMsg, fmt.Errorf("model server closed the stream after %s without a usable answer or tool call (HTTP %d, finish reason %q): %w", time.Since(requestStarted).Round(time.Second), resp.StatusCode, finishReason, ErrEmptyResponse)
	}

	var duration time.Duration
	if !generationStart.IsZero() {
		duration = time.Since(generationStart)
	}
	if callback, ok := ctx.Value(contextKeyGenerationDuration).(func(time.Duration)); ok {
		callback(duration)
	}

	return assistantMsg, nil
}

func (p *OpenAICompatibleProvider) checkContextOrTimeout(ctx, streamCtx context.Context, timedOut *atomic.Bool, prefix string) error {
	if timedOut.Load() && p.Config != nil && p.Config.Timeout > 0 {
		return fmt.Errorf("%s%d seconds: %w", prefix, p.Config.Timeout, context.DeadlineExceeded)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if streamCtx.Err() != nil {
		return streamCtx.Err()
	}
	return nil
}

func completionURL(endpoint string) string {
	base := strings.TrimRight(endpoint, "/")
	if strings.HasSuffix(base, "/chat/completions") {
		return base
	}
	if strings.HasSuffix(base, "/v1") {
		return base + "/chat/completions"
	}
	return base + "/v1/chat/completions"
}

type credentialContextKey struct{}

func (p *OpenAICompatibleProvider) requestKey(ctx context.Context) string {
	if key, ok := ctx.Value(credentialContextKey{}).(string); ok {
		return key
	}
	if p == nil || p.Config == nil {
		return ""
	}
	return config.ProviderConfig{APIKey: p.Config.APIKey}.ResolvedAPIKey()
}
