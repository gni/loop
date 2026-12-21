package agent

import (
	"encoding/json"
	"math"
	"strings"
	"time"

	"github.com/gni/loop/pkg/agent/tool"
	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/domain/message"
)

const (
	charsPerToken        = 2.5 // conservative ratio for overflow budgeting
	displayCharsPerToken = 3.8 // realistic BPE average for status bar estimates
)

func TokensFromChars(chars int) int {
	if chars <= 0 {
		return 0
	}
	tokens := int(math.Ceil(float64(chars) / charsPerToken))
	if tokens == 0 {
		return 1
	}
	return tokens
}

// DisplayTokensFromChars estimates BPE output tokens for live status-bar counters.
func DisplayTokensFromChars(chars int) int {
	if chars <= 0 {
		return 0
	}
	tokens := int(math.Ceil(float64(chars) / displayCharsPerToken))
	if tokens == 0 {
		return 1
	}
	return tokens
}

// CalcStreamTPS computes live generation speed in tokens per second.
func CalcStreamTPS(tokens int, start, now time.Time) float64 {
	if start.IsZero() || tokens <= 0 {
		return 0
	}
	if elapsed := now.Sub(start).Seconds(); elapsed >= 0.05 {
		return float64(tokens) / elapsed
	}
	return 0
}

type jsonByteCounter int

func (c *jsonByteCounter) Write(p []byte) (int, error) {
	*c += jsonByteCounter(len(p))
	return len(p), nil
}

func toolSchemaJSONBytes(tools []tool.Tool) int {
	if len(tools) == 0 {
		return 0
	}
	var count jsonByteCounter
	enc := json.NewEncoder(&count)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(tools); err != nil {
		return 0
	}
	if count > 0 {
		count-- // Encoder.Encode appends a single trailing newline.
	}
	return int(count)
}

func estimateDisplayToolSchemaTokens(tools []tool.Tool) int {
	n := toolSchemaJSONBytes(tools)
	if n == 0 {
		return 0
	}
	return DisplayTokensFromChars(n) + 4*len(tools)
}

func estimateDisplayMessageTokensFor(m db.Message, includeReasoning bool) int {
	return DisplayTokensFromChars(messageWireChars(m, includeReasoning)) + 4
}

func EstimateToolSchemaTokens(tools []tool.Tool) int {
	n := toolSchemaJSONBytes(tools)
	if n == 0 {
		return 0
	}
	return TokensFromChars(n) + 8*len(tools)
}

func messageContentChars(m db.Message, includeReasoning bool) int {
	chars := len(m.Content)
	if includeReasoning && m.Role == "assistant" {
		chars += len(m.ReasoningContent)
	}
	for _, tc := range m.ToolCalls {
		chars += len(tc.Function.Name) + len(tc.Function.Arguments)
	}
	for _, block := range m.ContentBlocks {
		if block.Type == "image" {
			chars += 4096
		} else if block.Type == "thinking" {
			if block.Signature != "" {
				chars += len(block.Text)
			}
		} else {
			chars += len(block.Text)
		}
	}
	return chars
}

func messageWireChars(m db.Message, includeReasoning bool) int {
	return messageContentChars(m, includeReasoning) + len(m.Role) + len(m.Name) + len(m.ToolCallID)
}

func EstimateMessageTokens(m db.Message) int {
	return EstimateMessageTokensWithReasoning(m, false)
}

func EstimateMessageTokensWithReasoning(m db.Message, includeReasoning bool) int {
	// Provider usage describes an entire request, not the size of this message.
	// Compaction must budget only the content actually sent on the wire.
	return TokensFromChars(messageWireChars(m, includeReasoning)) + 8
}

func CacheTokenTotals(history []db.Message) (int, int) {
	var reads, writes int
	for _, m := range history {
		if m.Usage != nil {
			reads += m.Usage.CacheRead
			writes += m.Usage.CacheWrite
			continue
		}
		reads += m.CacheReadTokens
		writes += m.CacheWriteTokens
	}
	return reads, writes
}

var DefaultContextTiers = []int{8192, 16384, 32768, 65536, 131072, 262144, 524288, 1048576}

func isExplicitSmallContextProfile(profile string) bool {
	p := strings.ToLower(strings.TrimSpace(profile))
	return p == "8k" || p == "local-8k"
}

// ResolveContextCeiling returns the maximum usable context window for cfg and
// the detected server/model limit. When auto-adaptation is enabled and
// context_window_limit is still at the conservative 8k default (without an
// explicit 8k profile), a larger serverLimit raises the ceiling so dynamic
// tier scaling can actually grow past 8k.
func ResolveContextCeiling(cfg *config.Config, serverLimit int) int {
	if cfg == nil {
		if serverLimit > 0 {
			return serverLimit
		}
		return config.DefaultContextWindowLimit
	}
	configuredLimit := cfg.ContextWindowLimit
	if configuredLimit <= 0 {
		configuredLimit = config.DefaultContextWindowLimit
	}
	if cfg.AutoAdaptContext && serverLimit > configuredLimit &&
		configuredLimit <= config.DefaultContextWindowLimit &&
		!isExplicitSmallContextProfile(cfg.ContextProfile) {
		return serverLimit
	}
	if serverLimit > 0 {
		return min(configuredLimit, serverLimit)
	}
	return configuredLimit
}

func adaptiveTierPromotionRatio(threshold float64) float64 {
	promote := 0.70
	if threshold > 0 && threshold < 0.80 {
		promote = max(0.40, threshold-0.10)
	}
	return promote
}

func GetAdaptiveContextLimit(currentTokens int, serverLimit int, configuredLimit int, minWindow int, autoAdapt bool) int {
	return getAdaptiveContextLimit(currentTokens, serverLimit, configuredLimit, minWindow, autoAdapt, 0, false)
}

func getAdaptiveContextLimit(currentTokens int, serverLimit int, configuredLimit int, minWindow int, autoAdapt bool, threshold float64, expandDefaultCeiling bool) int {
	maxCeiling := configuredLimit
	if maxCeiling <= 0 {
		maxCeiling = config.DefaultContextWindowLimit
	}
	if autoAdapt && expandDefaultCeiling && serverLimit > maxCeiling && maxCeiling <= config.DefaultContextWindowLimit {
		maxCeiling = serverLimit
	} else if serverLimit > 0 {
		maxCeiling = min(maxCeiling, serverLimit)
	}

	if !autoAdapt {
		return maxCeiling
	}

	if minWindow <= 0 {
		minWindow = config.DefaultMinContextWindow
	}
	if minWindow > maxCeiling {
		minWindow = maxCeiling
	}

	reserve := min(4096, max(1, maxCeiling/4))
	neededTokens := min(currentTokens, maxCeiling) + reserve
	promoteRatio := adaptiveTierPromotionRatio(threshold)

	var tierBuf [12]int
	tiers := tierBuf[:0]
	tiers = append(tiers, minWindow)
	for _, t := range DefaultContextTiers {
		if t > minWindow && t <= maxCeiling {
			tiers = append(tiers, t)
		}
	}
	if tiers[len(tiers)-1] < maxCeiling {
		tiers = append(tiers, maxCeiling)
	}

	for _, tier := range tiers {
		if tier >= maxCeiling {
			return maxCeiling
		}
		// Promote strictly before approaching the current tier's compaction
		// threshold so auto-adapt never traps compaction at intermediate tiers
		// (e.g. 27.8k < 32k-4k on 32k/64k/128k tiers).
		promoteAt := int(float64(tier) * promoteRatio)
		if tier >= neededTokens && (promoteAt <= 0 || currentTokens < promoteAt) {
			return tier
		}
	}

	return maxCeiling
}

func ResolveAdaptiveContextLimit(cfg *config.Config, serverLimit, currentTokens int) int {
	autoAdapt := true
	minWindow := config.DefaultMinContextWindow
	configuredLimit := config.DefaultContextWindowLimit
	threshold := 0.0
	expandDefault := true
	if cfg != nil {
		autoAdapt = cfg.AutoAdaptContext
		if cfg.MinContextWindow > 0 {
			minWindow = cfg.MinContextWindow
		}
		if cfg.ContextWindowLimit > 0 {
			configuredLimit = cfg.ContextWindowLimit
		}
		threshold = cfg.CompressionThreshold
		expandDefault = !isExplicitSmallContextProfile(cfg.ContextProfile)
	}
	return getAdaptiveContextLimit(currentTokens, serverLimit, configuredLimit, minWindow, autoAdapt, threshold, expandDefault)
}

func CalculateHistoryTokens(history []db.Message) (int, int) {
	var totalPrompt, totalCompletion, chars, systemChars int
	sawNonSlash := false
	for _, m := range history {
		if m.IsManualSlashCommand() {
			continue
		}
		isFirstMsg := !sawNonSlash
		sawNonSlash = true
		contentChars := messageContentChars(m, false)
		if isFirstMsg && m.Role == "system" && !m.IsContextSummary() {
			systemChars = contentChars
		}
		if m.IsContextSummary() {
			chars = systemChars
		}
		if m.Usage != nil {
			totalPrompt += m.Usage.Input
			totalCompletion += m.Usage.Output
		} else if m.Role == "assistant" && (m.PromptTokens > 0 || m.CompletionTokens > 0 || contentChars > 0 || m.ReasoningContent != "") {
			prompt := m.PromptTokens
			if prompt == 0 {
				prompt = DisplayTokensFromChars(chars)
			}
			comp := m.CompletionTokens
			if comp == 0 {
				comp = DisplayTokensFromChars(messageContentChars(m, true))
			}
			totalPrompt += prompt
			totalCompletion += comp
		}
		chars += contentChars
	}
	return totalPrompt, totalCompletion
}

func (a *Agent) preserveReasoningEnabled() bool {
	if a == nil {
		return false
	}
	a.LLMProviderMu.RLock()
	defer a.LLMProviderMu.RUnlock()
	pr, ok := a.LLMProvider.(interface{ PreserveReasoningEnabled() bool })
	return ok && pr.PreserveReasoningEnabled()
}

func (a *Agent) estimateActiveToolSchemaTokens(allowedTools []string) int {
	if a == nil || a.Registry == nil {
		return 0
	}
	tools := a.inferenceTools(a.Context(), allowedTools)
	return estimateDisplayToolSchemaTokens(prepareToolDefinitions(tools))
}

func (a *Agent) GetGlobalTokens(messages []db.Message, allowedTools []string) (int, int) {
	prompt, completion, _ := a.GetGlobalTokenUsage(messages, allowedTools)
	return prompt, completion
}

// advanceCompactionBoundary returns the last message index invalidated by a
// compaction summary at idx. Legacy summaries lacking a valid tail count
// invalidate the entire message slice.
func advanceCompactionBoundary(current, idx, total int, msg db.Message) int {
	if msg.CompactionTailMessages <= 0 || msg.CompactionTailMessages >= total-idx {
		return total
	}
	return max(current, idx+msg.CompactionTailMessages)
}

// lastMeasuredPromptIndex keeps the display and request budget on the same
// measurement. Compaction replaces earlier prompts, including the prompts
// measured for any assistant messages carried over in the retained tail.
func lastMeasuredPromptIndex(messages []db.Message, activeModel string) int {
	boundary, last := -1, -1
	for i, msg := range messages {
		if (msg.Role == "system" || msg.Role == "user") && (msg.Usage != nil || msg.IsContextSummary()) {
			last = -1
			boundary = advanceCompactionBoundary(boundary, i, len(messages), msg)
			if boundary >= len(messages) {
				// Legacy summaries without a reliable boundary stay estimated.
				return -1
			}
		}
		if i > boundary && msg.Role == "assistant" && msg.PromptTokens > 0 &&
			(activeModel == "" || msg.Model == "" || msg.Model == activeModel) {
			last = i
		}
	}
	return last
}

func (a *Agent) GetGlobalTokenUsage(messages []db.Message, allowedTools []string) (int, int, bool) {
	// Prefer exact provider-measured prompt tokens from the latest completed
	// assistant turn (when no post-turn compaction summary invalidated it),
	// adding a calibrated estimate only for unsent messages appended afterward.
	var activeModel string
	preserveReasoning := a.preserveReasoningEnabled()
	if a != nil {
		a.LLMProviderMu.RLock()
		if a.Config != nil {
			activeModel = a.Config.Model
		}
		a.LLMProviderMu.RUnlock()
		messages = inferenceMessages(a.Context(), messages)
	} else {
		messages = compactRuntimeMessages(messages)
	}
	messages = appendRequestMessages(messages[:0], messages, preserveReasoning)
	messages = message.PairedToolHistory(messages)

	lastMeasured := lastMeasuredPromptIndex(messages, activeModel)
	if lastMeasured >= 0 {
		base := messages[lastMeasured].PromptTokens
		if lastMeasured == len(messages)-1 {
			return base, 0, false
		}
		delta := estimateDisplayMessageTokensFor(messages[lastMeasured], preserveReasoning)
		for _, msg := range messages[lastMeasured+1:] {
			delta += estimateDisplayMessageTokensFor(msg, preserveReasoning)
		}
		return base + delta, 0, true
	}

	messageTokens := 0
	for _, msg := range messages {
		messageTokens += estimateDisplayMessageTokensFor(msg, preserveReasoning)
	}

	toolTokens := a.estimateActiveToolSchemaTokens(allowedTools)
	if estimate := messageTokens + toolTokens; estimate > 0 {
		return estimate, 0, true
	}
	return 0, 0, false
}

func (a *Agent) GetSessionTotalCompletionTokens(messages []db.Message) int {
	_, totalCompletion := CalculateHistoryTokens(messages)
	if a != nil {
		for _, r := range a.SubagentRuns() {
			totalCompletion += r.CompletionTokens
		}
	}
	return totalCompletion
}

func (a *Agent) GetLatestAssistantCompletionTokens(messages []db.Message) int {
	for i := len(messages) - 1; i >= 0; i-- {
		m := messages[i]
		if m.Role == "assistant" && m.CompletionTokens > 0 {
			return m.CompletionTokens
		}
	}
	return 0
}

func (a *Agent) detectedServerContextLimitLocked() int {
	serverLimit := 0
	if detector, ok := a.LLMProvider.(ContextLimitDetector); ok {
		serverLimit = detector.GetDetectedContextLimit()
	}
	if provider, ok := a.LLMProvider.(*OpenAICompatibleProvider); ok {
		if limit := provider.selectedModel().ContextWindow; limit > 0 {
			if serverLimit <= 0 || limit < serverLimit {
				serverLimit = limit
			}
		}
	}
	return serverLimit
}

// DetectedContextLimit returns the smallest positive context window reported by
// server probing or active model metadata (including /model find session models).
func (a *Agent) DetectedContextLimit() int {
	if a == nil {
		return 0
	}
	a.LLMProviderMu.RLock()
	defer a.LLMProviderMu.RUnlock()
	return a.detectedServerContextLimitLocked()
}

// GetContextCeiling returns the maximum usable context window for the active
// provider and configuration (used for compaction, tool output budgets, and
// capacity planning rather than the idle adaptive tier floor).
func (a *Agent) GetContextCeiling() int {
	if a == nil {
		return config.DefaultContextWindowLimit
	}
	a.LLMProviderMu.RLock()
	defer a.LLMProviderMu.RUnlock()
	return ResolveContextCeiling(a.Config, a.detectedServerContextLimitLocked())
}

func (a *Agent) GetEffectiveContextLimit(currentPromptTokens int) int {
	if a == nil {
		return config.DefaultContextWindowLimit
	}
	a.LLMProviderMu.RLock()
	limit := ResolveAdaptiveContextLimit(a.Config, a.detectedServerContextLimitLocked(), currentPromptTokens)
	a.LLMProviderMu.RUnlock()

	return limit
}
