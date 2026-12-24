package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gni/loop/pkg/agent/tool"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/domain/message"
	domaintool "github.com/gni/loop/pkg/domain/tool"
	transporthttp "github.com/gni/loop/pkg/transport/http"
	transportllm "github.com/gni/loop/pkg/transport/llm"
	"github.com/gni/loop/pkg/transport/sse"
)

type nativeUsage struct {
	Input      int `json:"input_tokens"`
	Output     int `json:"output_tokens"`
	CacheRead  int `json:"cache_read_input_tokens"`
	CacheWrite int `json:"cache_creation_input_tokens"`
	Details    struct {
		Cached int `json:"cached_tokens"`
	} `json:"input_tokens_details"`
}

type nativeItem struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	CallID    string          `json:"call_id"`
	Name      string          `json:"name"`
	Arguments string          `json:"arguments"`
	Text      string          `json:"text"`
	Input     json.RawMessage `json:"input"`
}

type nativeRequestInput struct {
	base                string
	modelName           string
	system              []string
	history             []db.Message
	tools               []tool.Tool
	maxTokens           int
	hasReasoningCap     bool
	canDisableReasoning bool
}

type nativeProtocol interface {
	buildRequest(p *OpenAICompatibleProvider, in nativeRequestInput) (endpoint string, payload any, err error)
	handleEvent(s *nativeStreamState, data []byte) (done bool, err error)
}

func nativeProtocolFor(api string) (nativeProtocol, error) {
	switch api {
	case "chat-completions":
		return chatCompletionsProtocol{}, nil
	case "responses":
		return responsesProtocol{}, nil
	case "messages":
		return anthropicProtocol{}, nil
	case "generate-content":
		return geminiProtocol{}, nil
	default:
		return nil, fmt.Errorf("unsupported provider API %q", api)
	}
}

func (p *OpenAICompatibleProvider) api() string {
	if p == nil || p.Config == nil {
		return "chat-completions"
	}
	if profile, exists := p.Config.Providers[p.Config.ActiveProvider]; exists && profile.API != "" {
		return profile.API
	}
	return "chat-completions"
}

func (p *OpenAICompatibleProvider) nativeRequestContext(ctx context.Context, messages []db.Message, tools []tool.Tool) (string, any, error) {
	if p == nil || p.Config == nil {
		return "", nil, fmt.Errorf("provider config is nil")
	}
	proto, err := nativeProtocolFor(p.api())
	if err != nil {
		return "", nil, err
	}
	base := strings.TrimRight(p.Config.Endpoint, "/")
	tools = prepareToolDefinitions(tools)
	clean, budget, err := p.prepareRequestMessages(ctx, messages, tools, false)
	if err != nil {
		return "", nil, err
	}
	// Sanitization already moved non-leading system messages into user turns.
	history := nativeHistory(mergeAdjacentUserMessages(clean))
	var system []string
	if len(history) > 0 && history[0].Role == "system" {
		system = []string{history[0].Content}
		history = history[1:]
	}

	caps := p.chatCapabilities()
	reasoningModes := p.selectedModel().Reasoning
	hasReasoningCap := len(reasoningModes) > 0 || caps.ReasoningEffort || caps.ThinkingControls || p.ThinkingEnabled()
	canDisableReasoning := hasReasoningCap
	if len(reasoningModes) > 0 {
		canDisableReasoning = slices.ContainsFunc(reasoningModes, func(v string) bool {
			s := strings.ToLower(strings.TrimSpace(v))
			return s == "off" || s == "none"
		})
	}
	return proto.buildRequest(p, nativeRequestInput{
		base:                base,
		modelName:           p.Config.ResolveModelAlias(p.Config.Model),
		system:              system,
		history:             history,
		tools:               tools,
		maxTokens:           budget.Output,
		hasReasoningCap:     hasReasoningCap,
		canDisableReasoning: canDisableReasoning,
	})
}

type nativeStreamState struct {
	streamCtx          context.Context
	api                string
	chunks             chan<- StreamChunk
	observer           ChunkDropObserver
	result             *db.Message
	text               strings.Builder
	reasoning          strings.Builder
	calls              map[int]*db.ToolCall
	argumentBuffers    toolArgumentBuffers
	itemIndexes        map[string]int
	thinking           map[int]*message.ContentBlock
	thinkingText       map[int]*strings.Builder
	thinkingSignatures map[int]*strings.Builder
	thinkingFilter     *transportllm.ThinkingStreamFilter
	budget             responseBudget
	outputErr          error
	generationStart    time.Time
	inputTokens        int
	complete           bool
	finish             string
	requestStarted     time.Time
	wireStatus         int
	onProgress         func()
}

func (s *nativeStreamState) recordProgress() {
	if s.onProgress != nil {
		s.onProgress()
	}
}

func (s *nativeStreamState) applyUsage(usage nativeUsage) {
	if usage.Input > 0 {
		s.inputTokens = max(s.inputTokens, usage.Input)
	}
	s.result.CacheReadTokens = max(s.result.CacheReadTokens, max(usage.CacheRead, usage.Details.Cached))
	s.result.CacheWriteTokens = max(s.result.CacheWriteTokens, usage.CacheWrite)
	if s.inputTokens > 0 || s.result.CacheReadTokens > 0 || s.result.CacheWriteTokens > 0 {
		if s.api == "messages" {
			s.result.PromptTokens = s.inputTokens + s.result.CacheReadTokens + s.result.CacheWriteTokens
		} else {
			s.result.PromptTokens = max(s.result.PromptTokens, s.inputTokens)
		}
	}
	if usage.Output > 0 {
		s.result.CompletionTokens = max(s.result.CompletionTokens, usage.Output)
	}
}

func (s *nativeStreamState) emit(kind, delta string) {
	if s.outputErr != nil {
		return
	}
	if s.outputErr = s.budget.add(delta); s.outputErr != nil {
		return
	}
	if delta != "" && s.generationStart.IsZero() {
		s.generationStart = time.Now()
	}
	if kind == "reasoning" {
		s.reasoning.WriteString(delta)
	} else {
		s.text.WriteString(delta)
	}
	if delta != "" {
		s.recordProgress()
	}
	emitChunkObserved(s.streamCtx, s.chunks, StreamChunk{Type: kind, Content: delta}, s.observer)
}

func (s *nativeStreamState) setCall(index int, item nativeItem) {
	if s.outputErr != nil {
		return
	}
	if index < 0 || len(s.calls) >= maxResponseToolCalls {
		s.outputErr = fmt.Errorf("invalid or excessive provider tool call index")
		return
	}
	_, knownItem := s.itemIndexes[item.ID]
	if s.calls[index] != nil || (item.ID != "" && knownItem) {
		s.outputErr = fmt.Errorf("duplicate provider tool call")
		return
	}
	if s.generationStart.IsZero() {
		s.generationStart = time.Now()
	}
	id := item.CallID
	if id == "" {
		id = item.ID
	}
	if id == "" {
		id = "call_" + db.NewUUID()
	}
	if item.Arguments == "" && len(item.Input) > 0 && string(item.Input) != "{}" {
		item.Arguments = string(item.Input)
	}
	if s.outputErr = s.budget.add(item.Name, item.Arguments); s.outputErr != nil {
		return
	}
	normName := domaintool.NormalizeName(item.Name)
	s.calls[index] = &db.ToolCall{ID: id, Type: "function", Function: db.ToolFunction{Name: normName, Arguments: item.Arguments}}
	s.argumentBuffers.replace(index, item.Arguments)
	if item.ID != "" {
		s.itemIndexes[item.ID] = index
	}
	s.recordProgress()
	emitChunkObserved(s.streamCtx, s.chunks, StreamChunk{Type: "tool_name", Content: normName, ToolCallIndex: index}, s.observer)
	if item.Arguments != "" {
		emitChunkObserved(s.streamCtx, s.chunks, StreamChunk{Type: "tool_call", Content: item.Arguments, ToolCallIndex: index}, s.observer)
	}
}

func (s *nativeStreamState) emitToolCallDelta(index int, delta string) {
	s.argumentBuffers.append(index, delta)
	if delta != "" {
		s.recordProgress()
	}
	emitChunkObserved(s.streamCtx, s.chunks, StreamChunk{Type: "tool_call", Content: delta, ToolCallIndex: index}, s.observer)
}

type postFinishGuard struct {
	ctx      context.Context
	cancel   context.CancelFunc
	timer    *time.Timer
	timedOut atomic.Bool
	grace    time.Duration
}

func newPostFinishGuard(parent context.Context, grace time.Duration) *postFinishGuard {
	ctx, cancel := context.WithCancel(parent)
	return &postFinishGuard{ctx: ctx, cancel: cancel, grace: grace}
}

func (g *postFinishGuard) arm() {
	if g.timer == nil && g.grace > 0 {
		g.timer = time.AfterFunc(g.grace, func() {
			g.timedOut.Store(true)
			g.cancel()
		})
	}
}

func (g *postFinishGuard) stop() {
	if g.timer != nil {
		g.timer.Stop()
	}
	g.cancel()
}

func reportGenerationDuration(ctx context.Context, generationStart time.Time) {
	var duration time.Duration
	if !generationStart.IsZero() {
		duration = time.Since(generationStart)
	}
	if callback, ok := ctx.Value(contextKeyGenerationDuration).(func(time.Duration)); ok {
		callback(duration)
	}
}

func checkStreamFinish(complete bool, finish string, requireFinish bool) error {
	if (!complete && !requireFinish) && finish == "" {
		return fmt.Errorf("provider stream ended before a completion marker: %w", ErrIncompleteResponse)
	}
	if requireFinish && (!complete || finish == "") {
		return fmt.Errorf("provider stream ended before completion: %w", ErrIncompleteResponse)
	}
	switch finish {
	case "length", "max_tokens", "MAX_TOKENS":
		return fmt.Errorf("provider stopped with %s: %w", finish, ErrOutputTruncated)
	case "MALFORMED_FUNCTION_CALL", "UNEXPECTED_TOOL_CALL":
		return fmt.Errorf("provider stopped with %s: %w", finish, ErrIncompleteResponse)
	case "SAFETY", "RECITATION", "content_filter", "PROHIBITED_CONTENT", "BLOCKLIST", "SPII", "IMAGE_SAFETY", "refusal":
		return fmt.Errorf("provider stopped with incomplete outcome %s", finish)
	}
	return nil
}

func finalizeStreamToolCalls(result *db.Message, calls map[int]*db.ToolCall, argumentBuffers toolArgumentBuffers) error {
	if len(calls) == 0 {
		return nil
	}
	argumentBuffers.flush(calls)
	if err := validateProviderCalls(calls); err != nil {
		return err
	}
	result.ToolCalls = orderedToolCalls(calls)
	return nil
}

func (p *OpenAICompatibleProvider) prepareStream(ctx context.Context, hasTools bool) (streamCtx context.Context, kick, markActive, markStreaming func(), timedOut *streamWatchdogState, stop func()) {
	timeoutDuration, activeIdleTimeout := p.streamTimeouts(hasTools)
	streamCtx, kick, markActive, markStreaming, timedOut, stop = startStreamWatchdogWithActiveIdle(ctx, timeoutDuration, activeIdleTimeout)
	if !p.ThinkingProbeChecked() {
		p.ProbeServerCapabilities(streamCtx)
		kick()
	}
	return streamCtx, kick, markActive, markStreaming, timedOut, stop
}

func (p *OpenAICompatibleProvider) streamNative(ctx context.Context, messages []db.Message, tools []tool.Tool, chunks chan<- StreamChunk) (retMsg *db.Message, retErr error) {
	if p == nil || p.Config == nil {
		return nil, fmt.Errorf("provider config is nil")
	}
	requestStarted := time.Now()
	wireID, wireStatus := 0, 0
	defer func() { p.finishWireResponse(wireID, wireStatus, requestStarted, retErr, retMsg) }()

	api := p.api()
	proto, err := nativeProtocolFor(api)
	if err != nil {
		return nil, err
	}
	streamCtx, _, markStreamActive, markStreaming, timedOut, stop := p.prepareStream(ctx, len(tools) > 0)
	defer stop()
	var (
		endpoint       string
		body           []byte
		estimatedInput int
	)
	if api == "chat-completions" {
		endpoint = completionURL(p.Config.Endpoint)
		body, estimatedInput, err = p.prepareChatCompletionRequestContext(streamCtx, messages, tools)
	} else {
		var payload any
		endpoint, payload, err = p.nativeRequestContext(streamCtx, messages, tools)
		if err == nil {
			if budget := p.ContextBudgetSnapshot(); budget != nil {
				estimatedInput = budget.EstimatedInput
			}
			body, err = json.Marshal(payload)
		}
	}
	if err != nil {
		return nil, err
	}
	response, wireID, err := p.doStreamPost(ctx, streamCtx, timedOut, api, endpoint, body)
	if api == "chat-completions" && err != nil && !p.streamOptionsUnsupported() && isStreamOptionsRejectedError(err) {
		p.markStreamOptionsUnsupported()
		if retryData, retryEst, prepErr := p.prepareChatCompletionRequestContext(streamCtx, messages, tools); prepErr == nil {
			body, estimatedInput = retryData, retryEst
			response, wireID, err = p.doStreamPost(ctx, streamCtx, timedOut, api, endpoint, body)
		}
	}
	if err != nil {
		return nil, err
	}
	wireStatus = response.StatusCode
	markStreamActive()
	defer response.Body.Close()

	result := &db.Message{Role: "assistant", Provider: p.Config.ActiveProvider, Model: p.Config.Model}
	defer func() {
		if result.PromptTokens > 0 && estimatedInput > 0 {
			p.requestCounter().observe(result.PromptTokens, estimatedInput)
		}
	}()

	state := &nativeStreamState{
		streamCtx:          streamCtx,
		api:                api,
		chunks:             chunks,
		observer:           p.chunkDropObserver(ctx),
		result:             result,
		calls:              make(map[int]*db.ToolCall),
		argumentBuffers:    make(toolArgumentBuffers),
		itemIndexes:        make(map[string]int),
		thinking:           make(map[int]*message.ContentBlock),
		thinkingText:       make(map[int]*strings.Builder),
		thinkingSignatures: make(map[int]*strings.Builder),
		requestStarted:     requestStarted,
		wireStatus:         wireStatus,
		onProgress:         markStreaming,
	}
	if api == "chat-completions" {
		emitRaw := func(kind, delta string) {
			if delta == "" {
				return
			}
			if kind == "reasoning" {
				state.reasoning.WriteString(delta)
			} else {
				state.text.WriteString(delta)
			}
			state.recordProgress()
			emitChunkObserved(state.streamCtx, chunks, StreamChunk{Type: kind, Content: delta}, state.observer)
		}
		state.thinkingFilter = transportllm.NewThinkingStreamFilter(
			func(text string) { emitRaw("text", text) },
			func(text string) { emitRaw("reasoning", text) },
		)
	}

	syncText := func() {
		if state.thinkingFilter != nil {
			state.thinkingFilter.Flush()
		}
		result.Content = state.text.String()
		result.ReasoningContent = state.reasoning.String()
		result.StopReason = state.finish
	}
	finalized := false
	defer func() {
		if !finalized {
			syncText()
		}
	}()

	guard := newPostFinishGuard(streamCtx, p.postFinishGrace())
	defer guard.stop()

	// Leave reader.OnActivity unset so SSE comments, keepalives, and blank
	// lines cannot extend the watchdog indefinitely. Pre-delta buffering gets
	// activeIdleTimeout via markStreamActive; once substantive deltas flow,
	// state.recordProgress resets the timer to initialTimeout on real progress.
	reader := sse.NewLimitedReader(response.Body, 128<<20)
	for {
		packet, err := reader.Read(guard.ctx)
		if err == io.EOF {
			break
		}
		if err != nil {
			if ctx.Err() == nil && streamCtx.Err() == nil && guard.timedOut.Load() && (state.complete || api == "chat-completions") && state.finish != "" {
				break
			}
			if timeout := p.checkContextOrTimeout(ctx, streamCtx, timedOut, "LLM stream timed out after "); timeout != nil {
				return result, timeout
			}
			if api == "chat-completions" {
				return result, fmt.Errorf("error reading stream: %w", err)
			}
			return result, err
		}
		data := strings.TrimSpace(packet.Data)
		if data == "" {
			continue
		}
		if data == "[DONE]" {
			state.complete = true
			break
		}
		done, err := proto.handleEvent(state, []byte(data))
		if err != nil {
			return result, err
		}
		if state.outputErr != nil {
			return result, state.outputErr
		}
		if done {
			break
		}
		if state.finish != "" && (state.complete || api == "chat-completions") {
			guard.arm()
		}
	}

	syncText()
	finalized = true

	if err := checkStreamFinish(state.complete, state.finish, api != "chat-completions"); err != nil {
		return result, err
	}
	if err := finalizeStreamToolCalls(result, state.calls, state.argumentBuffers); err != nil {
		return result, err
	}

	indexes := make([]int, 0, len(state.thinking))
	for index := range state.thinking {
		indexes = append(indexes, index)
	}
	sort.Ints(indexes)
	for _, index := range indexes {
		state.thinking[index].Text = state.thinkingText[index].String()
		state.thinking[index].Signature = state.thinkingSignatures[index].String()
		result.ContentBlocks = append(result.ContentBlocks, *state.thinking[index])
	}
	if !hasUsableAssistantResponse(result) {
		if api == "chat-completions" {
			return result, fmt.Errorf("model server closed the stream after %s without a usable answer or tool call (HTTP %d, finish reason %q): %w", time.Since(state.requestStarted).Round(time.Second), state.wireStatus, state.finish, ErrEmptyResponse)
		}
		return result, ErrEmptyResponse
	}
	reportGenerationDuration(ctx, state.generationStart)
	return result, nil
}

type chatCompletionsProtocol struct{}

func (chatCompletionsProtocol) buildRequest(*OpenAICompatibleProvider, nativeRequestInput) (string, any, error) {
	return "", nil, fmt.Errorf("chat-completions requests are prepared via prepareChatCompletionRequestContext")
}

func (chatCompletionsProtocol) handleEvent(s *nativeStreamState, data []byte) (bool, error) {
	var chunk transportllm.RawStreamChunk
	if err := json.Unmarshal(data, &chunk); err != nil {
		return false, fmt.Errorf("invalid stream data: %w", err)
	}
	if len(chunk.Error) > 0 && string(chunk.Error) != "null" {
		var upstream struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(chunk.Error, &upstream) == nil && upstream.Message != "" {
			return false, fmt.Errorf("model server returned a stream error: %s", transporthttp.RedactDiagnostic(upstream.Message))
		}
		return false, fmt.Errorf("model server returned a stream error: %.512s", transporthttp.RedactDiagnostic(string(chunk.Error)))
	}

	if chunk.Usage != nil {
		s.result.CacheReadTokens = max(s.result.CacheReadTokens, chunk.Usage.CacheReadTokens, chunk.Usage.PromptCacheHitTokens, chunk.Usage.CachedTokens, chunk.Usage.PromptTokensDetails.CachedTokens, chunk.Usage.InputTokensDetails.CachedTokens)
		s.result.CacheWriteTokens = max(s.result.CacheWriteTokens, chunk.Usage.CacheWriteTokens, chunk.Usage.PromptTokensDetails.CacheWriteTokens, chunk.Usage.PromptTokensDetails.CacheCreationTokens)
		in := max(chunk.Usage.PromptTokens, chunk.Usage.InputTokens)
		if chunk.Usage.PromptTokens == 0 && (chunk.Usage.CacheReadTokens > 0 || chunk.Usage.CacheWriteTokens > 0) {
			// Anthropic-style usage reports input_tokens exclusive of cache read/creation tokens.
			in = chunk.Usage.InputTokens + chunk.Usage.CacheReadTokens + chunk.Usage.CacheWriteTokens
		}
		if in > 0 {
			s.result.PromptTokens = max(s.result.PromptTokens, in)
		}
		if out := max(chunk.Usage.CompletionTokens, chunk.Usage.OutputTokens); out > 0 {
			s.result.CompletionTokens = max(s.result.CompletionTokens, out)
		}
	}
	if chunk.Timings != nil {
		if chunk.Timings.CacheN > 0 {
			s.result.CacheReadTokens = max(s.result.CacheReadTokens, chunk.Timings.CacheN)
		}
		if s.result.PromptTokens == 0 && (chunk.Timings.PromptN > 0 || chunk.Timings.CacheN > 0) {
			s.result.PromptTokens = chunk.Timings.PromptN + chunk.Timings.CacheN
		}
		if s.result.CompletionTokens == 0 && chunk.Timings.PredictedN > 0 {
			s.result.CompletionTokens = chunk.Timings.PredictedN
		}
	}

	if len(chunk.Choices) == 0 {
		return false, nil
	}
	choice := chunk.Choices[0]
	if s.finish != "" {
		switch s.finish {
		case "length", "max_tokens", "content_filter":
			return false, nil
		}
		if choice.Delta.Content != "" || choice.Delta.ReasoningContent != "" || len(choice.Delta.ToolCalls) > 0 ||
			choice.FinishReason != "" && choice.FinishReason != s.finish {
			return false, fmt.Errorf("provider sent more output after finish reason %q: %w", s.finish, ErrIncompleteResponse)
		}
		return false, nil
	}
	if err := s.budget.add(choice.Delta.Content, choice.Delta.ReasoningContent); err != nil {
		return false, err
	}
	if choice.FinishReason != "" {
		s.finish = choice.FinishReason
	}
	if (choice.Delta.ReasoningContent != "" || choice.Delta.Content != "" || len(choice.Delta.ToolCalls) > 0) && s.generationStart.IsZero() {
		s.generationStart = time.Now()
	}
	if choice.Delta.ReasoningContent != "" {
		s.reasoning.WriteString(choice.Delta.ReasoningContent)
		s.recordProgress()
		emitChunkObserved(s.streamCtx, s.chunks, StreamChunk{Type: "reasoning", Content: choice.Delta.ReasoningContent}, s.observer)
	}
	if choice.Delta.Content != "" {
		s.recordProgress()
		s.thinkingFilter.Feed(choice.Delta.Content)
	}
	if len(choice.Delta.ToolCalls) == 0 {
		return false, nil
	}
	s.thinkingFilter.Flush()
	for _, tc := range choice.Delta.ToolCalls {
		if err := s.budget.add(tc.ID, tc.Function.Name, tc.Function.Arguments); err != nil {
			return false, err
		}
		idx := resolveChatToolCallIndex(s.calls, tc)
		if idx < 0 {
			return false, fmt.Errorf("invalid tool call index %d", idx)
		}
		existing, ok := s.calls[idx]
		if !ok {
			if len(s.calls) >= maxResponseToolCalls {
				return false, fmt.Errorf("provider response exceeds %d tool calls", maxResponseToolCalls)
			}
			newTC := tc
			newTC.Function.Arguments = ""
			if newTC.ID == "" {
				newTC.ID = fmt.Sprintf("call_%d_%s", idx, db.NewUUID()[:8])
			}
			s.calls[idx] = &newTC
			existing = &newTC
		} else {
			if tc.ID != "" {
				existing.ID = tc.ID
			}
			if tc.Type != "" {
				existing.Type = tc.Type
			}
		}
		s.argumentBuffers.append(idx, tc.Function.Arguments)
		if tc.Function.Name != "" {
			tcName := domaintool.NormalizeName(tc.Function.Name)
			existing.Function.Name = tcName
			s.recordProgress()
			emitChunkObserved(s.streamCtx, s.chunks, StreamChunk{Type: "tool_name", Content: tcName, ToolCallIndex: idx}, s.observer)
		}
		if tc.Function.Arguments != "" {
			s.recordProgress()
			emitChunkObserved(s.streamCtx, s.chunks, StreamChunk{Type: "tool_call", Content: tc.Function.Arguments, ToolCallIndex: idx}, s.observer)
		}
	}
	return false, nil
}

func resolveChatToolCallIndex(calls map[int]*db.ToolCall, tc db.ToolCall) int {
	if tc.Index != nil {
		return *tc.Index
	}
	if tc.ID != "" {
		for existingIdx, existingCall := range calls {
			if existingCall.ID == tc.ID {
				return existingIdx
			}
		}
	}
	if tc.ID != "" || (tc.Function.Name != "" && len(calls) > 0) {
		idx := len(calls)
		for _, exists := calls[idx]; exists; _, exists = calls[idx] {
			idx++
		}
		return idx
	}
	if len(calls) > 0 {
		idx := -1
		for existingIdx := range calls {
			if existingIdx > idx {
				idx = existingIdx
			}
		}
		return idx
	}
	return 0
}
