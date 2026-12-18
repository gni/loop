package agent

import (
	"sort"
	"strings"

	"loop/pkg/config"
	"loop/pkg/db"
	"loop/pkg/domain/model"
)

// ModelUsageBreakdown holds aggregated token and cost metrics for one model bucket.
type ModelUsageBreakdown struct {
	Key        string
	Provider   string
	Model      string
	Subagent   bool
	Input      int
	Output     int
	CacheRead  int
	CacheWrite int
	Tokens     int
	Cost       float64
	CostKnown  bool
	Estimated  bool
	RateLabel  string
}

// SessionUsageSummary is the single source of truth for both status-bar cost
// and /tokens statistics across main conversation messages and subagent runs.
type SessionUsageSummary struct {
	Input      int
	Output     int
	CacheRead  int
	CacheWrite int
	Cost       float64
	CostKnown  bool
	Estimated  bool
	Breakdown  []ModelUsageBreakdown
}

// PricingForModel returns the configured per-1M pricing for a provider/model.
func (a *Agent) PricingForModel(providerName, modelID string) *model.Pricing {
	if a == nil {
		return nil
	}
	a.LLMProviderMu.RLock()
	cfg := a.Config
	a.LLMProviderMu.RUnlock()
	if cfg == nil {
		return nil
	}
	return cfg.PricingForModel(providerName, modelID)
}

// CalculateSessionCost sums total session cost across main conversation messages
// and subagent runs using SummarizeSessionUsage so the status bar and /tokens agree.
func (a *Agent) CalculateSessionCost(messages []db.Message) (cost float64, known bool) {
	summary := a.SummarizeSessionUsage(messages)
	return summary.Cost, summary.CostKnown
}

// SummarizeSessionUsage aggregates token counts and costs across main messages
// and subagent runs. When a provider reports exact usage it is used verbatim;
// when a provider omits usage on an assistant turn, realistic BPE estimates
// (with prefix-cache accounting when cache_read pricing is configured) are used
// and flagged via Estimated.
func (a *Agent) SummarizeSessionUsage(messages []db.Message) SessionUsageSummary {
	return a.summarizeMessagesUsage(messages, true, true)
}

func (a *Agent) summarizeMessagesUsage(messages []db.Message, includeSubagents, includeTools bool, allowedTools ...[]string) SessionUsageSummary {
	var summary SessionUsageSummary
	if a == nil {
		return summary
	}
	a.LLMProviderMu.RLock()
	cfg := a.Config
	a.LLMProviderMu.RUnlock()

	defaultModel, defaultProvider, currency := "", "", "$"
	if cfg != nil {
		defaultModel = cfg.Model
		defaultProvider = cfg.ActiveProvider
		currency = cfg.Currency
	}
	lookup := func(prov, mod string) *model.Pricing {
		if cfg == nil {
			return nil
		}
		if mod == "" {
			mod = defaultModel
		}
		if prov == "" {
			prov = defaultProvider
		}
		return cfg.PricingForModel(prov, mod)
	}

	if lookup(defaultProvider, defaultModel) != nil {
		summary.CostKnown = true
	}

	type bucketKey struct {
		provider string
		model    string
		subagent bool
	}
	type bucketTotals struct {
		input, output, cacheRead, cacheWrite int
		cost                                 float64
		costKnown                            bool
		estimated                            bool
	}
	buckets := map[bucketKey]*bucketTotals{}
	providersByModel := map[string]map[string]bool{}
	recordProvider := func(mod, prov string) {
		if prov == "" || mod == "" {
			return
		}
		if providersByModel[mod] == nil {
			providersByModel[mod] = make(map[string]bool)
		}
		providersByModel[mod][prov] = true
	}
	getBucket := func(k bucketKey) *bucketTotals {
		b := buckets[k]
		if b == nil {
			b = &bucketTotals{}
			buckets[k] = b
		}
		return b
	}

	// Compact runtime messages (e.g. edit diffs -> summaries) and include active
	// tool schema definitions so estimated token counts match everything sent to the API.
	preserveReasoning := a.preserveReasoningEnabled()
	toolTokens := 0
	if includeTools {
		var allowlist []string
		if len(allowedTools) > 0 {
			allowlist = allowedTools[0]
		}
		toolTokens = a.estimateActiveToolSchemaTokens(allowlist)
	}

	compacted := compactRuntimeMessages(messages)
	systemTokens := 0
	runningContextEst := toolTokens
	prevPrefixEst := 0
	compactionBoundary := -1
	prevProvider, prevModel := "", ""

	sawNonSlash := false
	for i, m := range compacted {
		if strings.HasPrefix(m.Content, "[user manually executed slash command:") {
			continue
		}
		isFirstMsg := !sawNonSlash
		sawNonSlash = true
		msgEst := estimateDisplayMessageTokensFor(m, preserveReasoning)
		if !m.IsContextSummary() && ((isFirstMsg && m.Role == "system") || (compactionBoundary < 0 && isPinnedRequestContext(m))) {
			systemTokens += msgEst
		}
		if m.IsContextSummary() {
			runningContextEst = systemTokens + toolTokens + msgEst
			prevPrefixEst = 0
			prevProvider, prevModel = "", ""
			if m.CompactionTailMessages > 0 {
				compactionBoundary = max(compactionBoundary, i+m.CompactionTailMessages)
			} else {
				compactionBoundary = len(compacted)
			}
		}

		inTok, outTok, crTok, cwTok := m.PromptTokens, m.CompletionTokens, m.CacheReadTokens, m.CacheWriteTokens
		var recordedCost *float64
		if m.Usage != nil {
			inTok, outTok, crTok, cwTok = m.Usage.Input, m.Usage.Output, m.Usage.CacheRead, m.Usage.CacheWrite
			recordedCost = m.Usage.Cost
		}
		if recordedCost == nil {
			recordedCost = m.Cost
		}
		inTokMeasured := inTok > 0
		hasReportedTokens := inTok+outTok+crTok+cwTok > 0
		hasRecordedCost := recordedCost != nil && (hasReportedTokens || *recordedCost > 0)

		prov := m.Provider
		if prov == "" {
			prov = defaultProvider
		}
		mod := m.Model
		if mod == "" && m.Role == "assistant" {
			mod = m.Name
		}
		if mod == "" {
			mod = defaultModel
		}

		var key bucketKey
		switch {
		case m.Role == "assistant":
			labelMod := mod
			if labelMod == "" {
				labelMod = "unknown"
			}
			key = bucketKey{provider: prov, model: labelMod}
			recordProvider(labelMod, prov)
		case m.IsContextSummary():
			if !hasReportedTokens && !hasRecordedCost {
				continue
			}
			key = bucketKey{model: "Compacted history"}
		case m.Role == "tool" || m.Role == "toolResult" || m.Role == "system" || m.Usage != nil:
			if !hasReportedTokens && !hasRecordedCost {
				runningContextEst += msgEst
				continue
			}
			key = bucketKey{model: "Tools/summaries"}
		default:
			runningContextEst += msgEst
			continue
		}

		msgEstimated := false
		var p *model.Pricing
		if key.model != "Tools/summaries" {
			p = lookup(prov, mod)
		}

		if m.Role == "assistant" && !hasRecordedCost {
			hasContent := messageContentChars(m, true) > 0
			if !hasReportedTokens && !hasContent {
				runningContextEst += msgEst
				continue
			}
			// Provider omitted input and/or output usage on this assistant turn:
			// estimate only the missing fields using realistic BPE ratios and
			// unchanged-prefix cache hits when cached pricing is configured.
			if inTok == 0 && (outTok > 0 || hasContent) {
				inTok = runningContextEst
				if crTok == 0 && p != nil && p.CacheRead != nil && prevPrefixEst > 0 && prov == prevProvider && mod == prevModel {
					crTok = min(prevPrefixEst, inTok)
				}
				msgEstimated = true
			}
			if outTok == 0 && hasContent {
				outTok = DisplayTokensFromChars(messageContentChars(m, true))
				msgEstimated = true
			}
		} else if !hasReportedTokens && !hasRecordedCost {
			if !m.IsContextSummary() {
				runningContextEst += msgEst
			}
			continue
		}

		b := getBucket(key)
		b.input += inTok
		b.output += outTok
		b.cacheRead += crTok
		b.cacheWrite += cwTok
		if msgEstimated {
			b.estimated = true
			summary.Estimated = true
		}

		if hasRecordedCost {
			b.cost += *recordedCost
			b.costKnown = true
		} else if p != nil && inTok+outTok+crTok+cwTok > 0 {
			if c := p.Cost(inTok, outTok, crTok, cwTok); c != nil {
				b.cost += *c
				b.costKnown = true
			}
		}

		if m.Role == "assistant" && i > compactionBoundary {
			if inTokMeasured {
				runningContextEst = inTok
			}
			prevPrefixEst = runningContextEst
			prevProvider, prevModel = prov, mod
		}
		if !m.IsContextSummary() {
			runningContextEst += msgEst
		}
	}

	if includeSubagents {
		for _, r := range a.SubagentRuns() {
			if r.PromptTokens+r.CompletionTokens == 0 && r.Cost == 0 {
				continue
			}
			prov := r.Provider
			if prov == "" {
				prov = defaultProvider
			}
			mod := r.Model
			if mod == "" {
				mod = defaultModel
			}
			labelMod := mod
			if labelMod == "" {
				labelMod = "unknown"
			}
			key := bucketKey{provider: prov, model: labelMod, subagent: true}
			recordProvider(labelMod, prov)
			b := getBucket(key)
			b.input += r.PromptTokens
			b.output += r.CompletionTokens
			b.cacheRead += r.CacheReadTokens
			b.cacheWrite += r.CacheWriteTokens
			if r.Estimated {
				b.estimated = true
				summary.Estimated = true
			}
			if r.Cost > 0 {
				b.cost += r.Cost
				b.costKnown = true
			} else if p := lookup(prov, mod); p != nil {
				if c := p.Cost(r.PromptTokens, r.CompletionTokens, r.CacheReadTokens, r.CacheWriteTokens); c != nil {
					b.cost += *c
					b.costKnown = true
				}
			}
		}
	}

	out := make([]ModelUsageBreakdown, 0, len(buckets))
	for key, b := range buckets {
		totalTok := b.input + b.output
		if b.cost == 0 && totalTok == 0 {
			continue
		}
		label := key.model
		if key.provider != "" && (len(providersByModel[key.model]) > 1 || key.subagent) {
			label = key.provider + ":" + key.model
		}
		if key.subagent {
			label += " (sub)"
		}
		rateLabel := ""
		if key.model != "Tools/summaries" && key.model != "Compacted history" {
			if p := lookup(key.provider, key.model); p != nil {
				rateLabel = config.FormatPricingSummaryIn(currency, *p)
			}
		}
		out = append(out, ModelUsageBreakdown{
			Key:        label,
			Provider:   key.provider,
			Model:      key.model,
			Subagent:   key.subagent,
			Input:      b.input,
			Output:     b.output,
			CacheRead:  b.cacheRead,
			CacheWrite: b.cacheWrite,
			Tokens:     totalTok,
			Cost:       b.cost,
			CostKnown:  b.costKnown,
			Estimated:  b.estimated,
			RateLabel:  rateLabel,
		})
		summary.Input += b.input
		summary.Output += b.output
		summary.CacheRead += b.cacheRead
		summary.CacheWrite += b.cacheWrite
		summary.Cost += b.cost
		if b.costKnown {
			summary.CostKnown = true
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Cost != out[j].Cost {
			return out[i].Cost > out[j].Cost
		}
		return out[i].Tokens > out[j].Tokens
	})
	summary.Breakdown = out
	return summary
}

// EstimateLivePromptCacheRead estimates how many tokens of the in-flight prompt
// hit the provider's prompt cache when cache_read pricing is configured, avoiding
// artificial full-input cost spikes during multi-step tool loops.
func EstimateLivePromptCacheRead(messages []db.Message, promptEst int, provider, modelID string) int {
	return estimateLivePromptCacheRead(messages, promptEst, 0, false, provider, modelID)
}

func (a *Agent) estimateLivePromptCacheRead(messages []db.Message, allowedTools []string, promptEst int, provider, modelID string) int {
	return estimateLivePromptCacheRead(
		messages,
		promptEst,
		a.estimateActiveToolSchemaTokens(allowedTools),
		a.preserveReasoningEnabled(),
		provider,
		modelID,
	)
}

func estimateLivePromptCacheRead(messages []db.Message, promptEst, toolTokens int, preserveReasoning bool, provider, modelID string) int {
	if promptEst <= 0 {
		return 0
	}
	compacted := compactRuntimeMessages(messages)
	systemTokens := 0
	runningEst := toolTokens
	prevPrompt := 0
	compactionBoundary := -1
	assistantTurns := 0
	measuredTurns := 0
	sawCacheRead := false
	lastProvider, lastModel := "", ""

	sawNonSlash := false
	for i, m := range compacted {
		if strings.HasPrefix(m.Content, "[user manually executed slash command:") {
			continue
		}
		isFirstMsg := !sawNonSlash
		sawNonSlash = true
		msgEst := estimateDisplayMessageTokensFor(m, preserveReasoning)
		if !m.IsContextSummary() && ((isFirstMsg && m.Role == "system") || (compactionBoundary < 0 && isPinnedRequestContext(m))) {
			systemTokens += msgEst
		}
		if m.IsContextSummary() {
			runningEst = systemTokens + toolTokens + msgEst
			prevPrompt = 0
			assistantTurns = 0
			measuredTurns = 0
			sawCacheRead = false
			lastProvider, lastModel = "", ""
			if m.CompactionTailMessages > 0 {
				compactionBoundary = max(compactionBoundary, i+m.CompactionTailMessages)
			} else {
				compactionBoundary = len(compacted)
			}
			continue
		}
		if m.Role == "assistant" && i > compactionBoundary {
			prov := m.Provider
			if prov == "" {
				prov = provider
			}
			mod := m.Model
			if mod == "" {
				mod = m.Name
			}
			if mod == "" {
				mod = modelID
			}
			if prov != lastProvider || mod != lastModel {
				assistantTurns = 0
				measuredTurns = 0
				sawCacheRead = false
			}
			assistantTurns++
			lastProvider, lastModel = prov, mod
			inTok, crTok := m.PromptTokens, m.CacheReadTokens
			if m.Usage != nil {
				inTok, crTok = m.Usage.Input, m.Usage.CacheRead
			}
			if inTok > 0 {
				measuredTurns++
				prevPrompt = inTok
				runningEst = inTok
				if crTok > 0 {
					sawCacheRead = true
				}
			} else {
				prevPrompt = runningEst
			}
		}
		runningEst += msgEst
	}

	if assistantTurns == 0 || prevPrompt <= 0 || lastProvider != provider || lastModel != modelID {
		return 0
	}
	// If the server already reported exact usage on multiple consecutive turns
	// with zero cache hits, respect that and do not assume prompt caching.
	if measuredTurns >= 2 && !sawCacheRead {
		return 0
	}
	return min(prevPrompt, promptEst)
}
