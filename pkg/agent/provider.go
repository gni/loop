package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gni/loop/pkg/agent/run"
	"github.com/gni/loop/pkg/agent/tool"
	"github.com/gni/loop/pkg/buildinfo"
	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/domain/model"
	domaintool "github.com/gni/loop/pkg/domain/tool"
	transporthttp "github.com/gni/loop/pkg/transport/http"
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
// called (after HTTP 200 stream headers arrive), then allows activeIdleTimeout
// while waiting for the first substantive delta (so backends that buffer large
// native tool calls do not time out prematurely). Once markStreaming is called,
// subsequent kicks reset to initialTimeout so mid-stream stalls fail promptly.
type streamWatchdogState struct {
	fired    atomic.Bool
	duration atomic.Int64
}

func (s *streamWatchdogState) Load() bool {
	return s != nil && s.fired.Load()
}

func startStreamWatchdogWithActiveIdle(ctx context.Context, initialTimeout, activeIdleTimeout time.Duration) (context.Context, func(), func(), func(), *streamWatchdogState, func()) {
	streamCtx, cancelStream := context.WithCancel(ctx)
	var state streamWatchdogState
	var activeStream atomic.Bool
	var streaming atomic.Bool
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

	markStreaming := func() {
		streaming.Store(true)
		kick()
	}

	if initialTimeout > 0 {
		currentLimit := initialTimeout
		state.duration.Store(int64(currentLimit))
		go func() {
			timer := time.NewTimer(currentLimit)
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
					currentLimit = initialTimeout
					if activeStream.Load() && !streaming.Load() {
						currentLimit = activeIdleTimeout
					}
					state.duration.Store(int64(currentLimit))
					timer.Reset(currentLimit)
				case <-timer.C:
					state.fired.Store(true)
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

	return streamCtx, kick, markActive, markStreaming, &state, stop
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
	timedOut *streamWatchdogState,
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
	if p == nil || p.Config == nil {
		return nil, fmt.Errorf("provider config is nil")
	}
	p.clearContextBudget()
	defer func() {
		runErr = classifyInferenceFailure(runErr)
		p.refreshContextAfterOverflow(ctx, runErr)
		if result != nil {
			if runErr != nil {
				result.ToolCalls = nil
				result.ContentBlocks = nil
			}
			seen := make(map[string]bool, len(result.ToolCalls))
			for index := range result.ToolCalls {
				call := &result.ToolCalls[index]
				call.Function.Name = domaintool.NormalizeName(call.Function.Name)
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
	messages = p.stripUnsupportedImages(ctx, messages)
	return p.streamNative(ctx, messages, tools, chunkChan)
}

func (p *OpenAICompatibleProvider) checkContextOrTimeout(ctx, streamCtx context.Context, timedOut *streamWatchdogState, prefix string) error {
	if timedOut.Load() {
		secs := 0
		if d := time.Duration(timedOut.duration.Load()); d > 0 {
			secs = max(1, int(d.Round(time.Second)/time.Second))
		} else if p.Config != nil && p.Config.Timeout > 0 {
			secs = p.Config.Timeout
		}
		if secs > 0 {
			return fmt.Errorf("%s%d seconds: %w", prefix, secs, context.DeadlineExceeded)
		}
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
	if transporthttp.HasAPIVersionSuffix(base) {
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
