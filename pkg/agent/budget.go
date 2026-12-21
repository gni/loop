package agent

import (
	"context"
	"fmt"
	"math"

	"github.com/gni/loop/pkg/agent/run"
	"github.com/gni/loop/pkg/agent/tool"
	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/domain/limits"
	"github.com/gni/loop/pkg/domain/message"
)

func requestTokens(messages []db.Message) int {
	return requestTokensFor(messages, false)
}

func requestTokensFor(messages []db.Message, includeReasoning bool) int {
	tokens := 0
	for _, msg := range messages {
		tokens += EstimateMessageTokensWithReasoning(msg, includeReasoning)
	}
	return tokens
}

// calibratedHistoryPromptAnchor finds the latest assistant message after any
// compaction boundary whose PromptTokens came from the active model. This lets
// request budgeting stay aligned with the server's real tokenizer when the
// endpoint does not expose /chat/completions/input_tokens.
func (p *OpenAICompatibleProvider) calibratedHistoryPromptAnchor(messages []db.Message, schemaTokens int, includeReasoning bool) (measuredIndex, measuredPrompt, prefixApprox int) {
	activeModel := ""
	if p != nil && p.Config != nil {
		activeModel = p.Config.Model
	}
	measuredIndex = lastMeasuredPromptIndex(messages, activeModel)
	if measuredIndex < 0 {
		return -1, 0, 0
	}
	return measuredIndex, messages[measuredIndex].PromptTokens, requestTokensFor(messages[:measuredIndex], includeReasoning) + schemaTokens
}

func (p *OpenAICompatibleProvider) budgetRequestContextWithFallback(ctx context.Context, messages []db.Message, tools []tool.Tool, compactFallback func() []db.Message) ([]db.Message, ContextBudget, error) {
	preserveReasoning := p.PreserveReasoningEnabled()
	schemaTokens := EstimateToolSchemaTokens(tools)
	clean := message.PairedToolHistory(messages)
	anchorIdx, anchorPrompt, anchorApprox := p.calibratedHistoryPromptAnchor(clean, schemaTokens, preserveReasoning)
	calibratedScale := 0.0
	if anchorIdx >= 0 && anchorApprox > 0 {
		// Retain a 5% cushion above the server's observed token density.
		calibratedScale = max(0.45, min(2.0, (float64(anchorPrompt)/float64(anchorApprox))*1.05))
	}
	// Each candidate's breakdown already contains its uncalibrated total.
	// Keep it with that candidate instead of estimating the transcript twice.
	budget := contextBreakdownFor(clean, schemaTokens, preserveReasoning)
	initialTokens := budget.EstimatedInput
	if anchorIdx >= 0 {
		// Replace only the measured prefix. The remaining messages retain their estimates.
		initialTokens += anchorPrompt - anchorApprox
	}
	serverLimit := p.GetDetectedContextLimit()
	selected := p.selectedModel()
	if selected.ContextWindow > 0 && (serverLimit <= 0 || selected.ContextWindow < serverLimit) {
		serverLimit = selected.ContextWindow
	}
	ceilingLimit := ResolveContextCeiling(p.Config, serverLimit)
	contextLimit := ResolveAdaptiveContextLimit(p.Config, serverLimit, initialTokens)
	taskLimit := run.RequestTokenLimit(ctx)
	if taskLimit < 0 {
		return nil, ContextBudget{}, run.ErrTokenBudget
	}
	if taskLimit > 0 {
		ceilingLimit = min(ceilingLimit, taskLimit)
		contextLimit = min(contextLimit, taskLimit)
	}
	if contextLimit > ceilingLimit {
		contextLimit = ceilingLimit
	}
	output := config.DefaultMaxCompletionTokens
	if p.Config != nil && p.Config.MaxCompletionTokens > 0 {
		output = p.Config.MaxCompletionTokens
	}
	if selected.MaxOutput > 0 {
		output = min(output, selected.MaxOutput)
	}
	output = min(output, max(1, ceilingLimit/4))

	var floor, headroom, available, preferredOutput, preferredAvailable int
	recomputeWindow := func(limit int) {
		contextLimit = limit
		floor = min(output, limits.For(p).CompletionTokenFloor, max(1, contextLimit/16))
		// JSON framing, tool wrappers, and tokenizer differences are not captured
		// by the character-based fallback estimate. Preserve a small safety margin.
		headroom = max(64, contextLimit/20)
		available = contextLimit - floor - headroom
		// Reserve only a practical output floor before mutating or evicting history.
		// Using the full MaxCompletionTokens ceiling (e.g. 32k on a 128k window)
		// here would trigger premature history compaction around 89k tokens and
		// wipe the KV cache long before auto-compaction (109k), even though
		// budget.Output already clamps max_tokens smoothly to ceilingLimit-used-headroom.
		preferredOutput = min(output, max(floor, min(2048, contextLimit/16)))
		preferredAvailable = contextLimit - preferredOutput - headroom
	}
	recomputeWindow(contextLimit)
	if available <= 0 && p.Config != nil && p.Config.AutoAdaptContext && contextLimit < ceilingLimit {
		recomputeWindow(ceilingLimit)
	}
	if available <= 0 {
		if taskLimit > 0 {
			return nil, ContextBudget{}, fmt.Errorf("%w: reserved output (%d) and safety headroom (%d) exceed the remaining %d tokens; omit max_tokens to use the default cumulative budget", run.ErrTokenBudget, floor, headroom, taskLimit)
		}
		return nil, ContextBudget{}, &run.InferenceFailure{Kind: run.ContextOverflow, Cause: fmt.Errorf("reserved output exceeds model context limit %d", contextLimit)}
	}
	originalCount := len(clean)
	// A measured request may have a different token density than the fallback.
	// Retain the conservative ratio if the server becomes unavailable mid-trim.
	ratio := p.requestCounter().estimateScale()
	used := 0
	measured := false
	measure := func(allowAnchor bool) error {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		approximate := budget.EstimatedInput
		used, measured = p.countRequestTokens(ctx, clean, tools, output)
		if measured {
			ratio = max(ratio, float64(used)/float64(max(1, approximate)))
		} else if allowAnchor && anchorIdx >= 0 {
			used = initialTokens
			if calibratedScale > 0 {
				if scaled := int(math.Ceil(float64(approximate) * calibratedScale)); scaled > used && schemaTokens > anchorPrompt {
					used = scaled
				}
			}
		} else {
			scale := ratio
			if calibratedScale > 0 && ratio <= 1 {
				scale = calibratedScale
			}
			scaled := math.Ceil(float64(approximate) * scale)
			maximum := int(^uint(0) >> 1)
			if scaled >= float64(maximum) {
				used = maximum
			} else {
				used = int(scaled)
			}
		}
		if p.Config != nil && p.Config.AutoAdaptContext && contextLimit < ceilingLimit {
			promoted := ResolveAdaptiveContextLimit(p.Config, serverLimit, used)
			if taskLimit > 0 {
				promoted = min(promoted, taskLimit)
			}
			promoted = min(promoted, ceilingLimit)
			if promoted > contextLimit {
				recomputeWindow(promoted)
			}
			if used > preferredAvailable && contextLimit < ceilingLimit {
				recomputeWindow(ceilingLimit)
			}
		}
		outputCeiling := contextLimit
		if p.Config != nil && p.Config.AutoAdaptContext && ceilingLimit > outputCeiling {
			outputCeiling = ceilingLimit
		}
		budget.Limit, budget.Input, budget.Headroom = contextLimit, used, headroom
		budget.Output = max(0, min(output, outputCeiling-used-headroom))
		budget.Measured, budget.Removed = measured, originalCount-len(clean)
		p.setContextBudget(budget)
		return nil
	}

	// Stage 1: measure/estimate initial candidate.
	if err := measure(true); err != nil {
		return nil, ContextBudget{}, err
	}
	if used <= preferredAvailable {
		run.RecordRequestBudget(ctx, used, budget.Output)
		return clean, budget, nil
	}

	// Stage 2: run historical tool output compaction once before evicting messages,
	// preserving KV cache prefixes during normal turns.
	if compactFallback != nil {
		approximate := budget.EstimatedInput
		candidate := message.PairedToolHistory(compactFallback())
		if next := contextBreakdownFor(candidate, schemaTokens, preserveReasoning); next.EstimatedInput < approximate {
			clean, budget = candidate, next
			if err := measure(false); err != nil {
				return nil, ContextBudget{}, err
			}
			if used <= preferredAvailable {
				run.RecordRequestBudget(ctx, used, budget.Output)
				return clean, budget, nil
			}
		}
	}

	// Stage 3: up to 3 bounded trim iterations.
	for range 3 {
		approximate := budget.EstimatedInput
		target := preferredAvailable - schemaTokens
		if measured || used != approximate {
			// Leave a little room for the changed template when pruning old units.
			target = int(float64(preferredAvailable)*float64(approximate)/float64(max(1, used))*0.95) - schemaTokens
		}
		trimmed := message.PairedToolHistory(trimMessagesToTokenBudgetFor(clean, max(0, target), preserveReasoning))
		// An omission marker can replace a large turn without reducing the message count.
		next := contextBreakdownFor(trimmed, schemaTokens, preserveReasoning)
		if next.EstimatedInput >= approximate {
			break
		}
		clean, budget = trimmed, next
		if err := measure(false); err != nil {
			return nil, ContextBudget{}, err
		}
		if used <= preferredAvailable {
			run.RecordRequestBudget(ctx, used, budget.Output)
			return clean, budget, nil
		}
	}
	if used <= available {
		run.RecordRequestBudget(ctx, used, budget.Output)
		return clean, budget, nil
	}
	qualifier := "approximately "
	if measured {
		qualifier = ""
	}
	if taskLimit > 0 {
		return nil, ContextBudget{}, fmt.Errorf("%w: required input and output cannot fit the remaining %d tokens (need %s%d input + %d output + %d safety; system %d, tools %d, task %d, evidence %d, history %d estimated); omit max_tokens to use the default cumulative budget", run.ErrTokenBudget, taskLimit, qualifier, used, floor, headroom, budget.System, budget.Tools, budget.Task, budget.Evidence, budget.History)
	}
	return nil, ContextBudget{}, &run.InferenceFailure{Kind: run.ContextOverflow, Cause: fmt.Errorf("required context needs %s%d input tokens plus %d output and %d safety tokens; limit %d (system %d, tools %d, task %d, evidence %d, history %d estimated)", qualifier, used, floor, headroom, contextLimit, budget.System, budget.Tools, budget.Task, budget.Evidence, budget.History)}
}
