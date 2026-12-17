package agent

import (
	"math"
	"testing"

	"loop/pkg/config"
	"loop/pkg/db"
	"loop/pkg/domain/model"
)

func TestCalculateSessionCostRetroactiveAndSubagents(t *testing.T) {
	a := testAgent(t)
	a.Config.Model = "gpt-4o"

	cr := 0.5
	if err := a.Config.SetModelPricing("gpt-4o", model.Pricing{Input: 2.0, Output: 10.0, CacheRead: &cr}); err != nil {
		t.Fatalf("SetModelPricing gpt-4o: %v", err)
	}
	if err := a.Config.SetModelPricing("qwen-coder", model.Pricing{Input: 0.2, Output: 0.6}); err != nil {
		t.Fatalf("SetModelPricing qwen-coder: %v", err)
	}

	recorded := 0.05
	msgs := []db.Message{
		// Message with already-recorded cost.
		{Role: "assistant", Model: "gpt-4o", PromptTokens: 1000, CompletionTokens: 500, Cost: &recorded},
		// Earlier message without recorded cost (retroactively priced via ModelPricing).
		// 100k uncached * $2/1M = $0.20, 100k cache_read * $0.5/1M = $0.05, 50k out * $10/1M = $0.50 => $0.75.
		{Role: "assistant", Model: "gpt-4o", PromptTokens: 200_000, CompletionTokens: 50_000, CacheReadTokens: 100_000},
	}

	// Subagent run using a different model.
	// 500k in * $0.2/1M = $0.10, 100k out * $0.6/1M = $0.06 => $0.16.
	a.subagentMu.Lock()
	a.subagentRuns = append(a.subagentRuns, &SubagentRunRecord{
		ID:               "sub-1",
		Name:             "researcher",
		Model:            "qwen-coder",
		PromptTokens:     500_000,
		CompletionTokens: 100_000,
	})
	a.subagentMu.Unlock()

	cost, known := a.CalculateSessionCost(msgs)
	if !known {
		t.Fatalf("expected session cost to be known")
	}
	want := 0.05 + 0.75 + 0.16
	if math.Abs(cost-want) > 1e-9 {
		t.Fatalf("CalculateSessionCost = %.6f, want %.6f", cost, want)
	}
}

func TestCalculateSessionCostSameModelAcrossDifferentProviders(t *testing.T) {
	a := testAgent(t)
	a.Config.Providers["openrouter"] = config.ProviderConfig{Name: "openrouter", Endpoint: "https://openrouter.ai/api/v1"}
	a.Config.Providers["local"] = config.ProviderConfig{Name: "local", Endpoint: "http://127.0.0.1:8000/v1"}
	_ = a.Config.SetModelPricing("openrouter:Qwen/Qwen2.5-Coder-32B", model.Pricing{Input: 1.0, Output: 2.0})
	_ = a.Config.SetModelPricing("local:Qwen/Qwen2.5-Coder-32B", model.Pricing{Input: 0, Output: 0})

	msgs := []db.Message{
		// Paid turn on openrouter: 1M in * $1 + 500k out * $2 = $2.00
		{Role: "assistant", Provider: "openrouter", Model: "Qwen/Qwen2.5-Coder-32B", PromptTokens: 1_000_000, CompletionTokens: 500_000},
		// Free turn on local with the EXACT same model name: $0.00
		{Role: "assistant", Provider: "local", Model: "Qwen/Qwen2.5-Coder-32B", PromptTokens: 1_000_000, CompletionTokens: 500_000},
	}

	cost, known := a.CalculateSessionCost(msgs)
	if !known || math.Abs(cost-2.0) > 1e-9 {
		t.Fatalf("CalculateSessionCost same model across providers = (%.6f, %v), want (2.0, true)", cost, known)
	}
}

func TestCalculateSessionCostDoesNotDropToZeroOnOmittedToolUsage(t *testing.T) {
	a := testAgent(t)
	a.Config.Model = "gpt-4o"
	_ = a.Config.SetModelPricing("gpt-4o", model.Pricing{Input: 2.5, Output: 10.0})

	msgs := []db.Message{
		{Role: "user", Content: "Read main.go and inspect the initialization."},
		{
			Role:      "assistant",
			Model:     "gpt-4o",
			ToolCalls: []db.ToolCall{{ID: "c1", Function: db.ToolFunction{Name: "read", Arguments: `{"path":"main.go"}`}}},
		},
	}
	cost, known := a.CalculateSessionCost(msgs)
	if !known || cost <= 0 {
		t.Fatalf("expected positive estimated cost when server omits usage on tool-call turn, got (%.6f, %v)", cost, known)
	}
}
