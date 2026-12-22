package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/gni/loop/pkg/agent/run"
	"github.com/gni/loop/pkg/agent/tool"
	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/db"
)

type noUsageMockProvider struct {
	budget *ContextBudget
}

func (p *noUsageMockProvider) StreamChatCompletions(ctx context.Context, _ []db.Message, _ []tool.Tool, _ chan<- StreamChunk) (*db.Message, error) {
	run.RecordRequestBudget(ctx, p.budget.Input, p.budget.Output)
	if err := run.RecordRequestAttempt(ctx); err != nil {
		return nil, err
	}
	return &db.Message{Role: "assistant", Content: "done"}, nil
}

func (p *noUsageMockProvider) CheckThinkingSupport(context.Context) bool { return false }

func (p *noUsageMockProvider) ContextBudgetSnapshot() *ContextBudget {
	cp := *p.budget
	return &cp
}

func TestStreamChatCompletionsRefundsReservationWhenUsageOmitted(t *testing.T) {
	cfg := config.DefaultConfig()
	a := NewAgentAt(cfg, "", nil, t.TempDir())
	t.Cleanup(a.CancelLifetime)
	a.LLMProvider = &noUsageMockProvider{budget: &ContextBudget{Input: 400, Output: 8000}}

	ctx := run.WithTotalTokenBudget(t.Context(), 10000)
	_, _, _, err := a.StreamChatCompletionsIsolated(ctx, []db.Message{{Role: "user", Content: "hi"}}, nil, make(chan StreamChunk, 4))
	if err != nil {
		t.Fatalf("StreamChatCompletionsIsolated: %v", err)
	}
	used, _ := run.TotalTokenBudgetUsage(ctx)
	if used >= 2000 {
		t.Fatalf("expected unused output reservation to be refunded, got used=%d", used)
	}
	if used <= 400 {
		t.Fatalf("expected measured input (400) + output estimate to be charged, got used=%d", used)
	}
}

func TestSubagentAllowlistSkipsDefaultLoadSkill(t *testing.T) {
	a := NewAgentAt(config.DefaultConfig(), "", nil, t.TempDir())
	t.Cleanup(a.CancelLifetime)

	defaultTools := a.resolveChildAllowlist(resolvedSubagentSpec{Name: "worker", TaskKind: "code"}, false)
	for _, name := range defaultTools {
		if name == "load_skill" {
			t.Fatalf("expected default subagent allowlist to omit load_skill, got %v", defaultTools)
		}
	}

	explicitTools := a.resolveChildAllowlist(resolvedSubagentSpec{Name: "worker", TaskKind: "custom", Tools: []string{"read", "load_skill"}}, false)
	found := false
	for _, name := range explicitTools {
		if name == "load_skill" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected explicit load_skill to remain allowed, got %v", explicitTools)
	}
}

func TestFormatSubagentResultIncludesUsageBreakdown(t *testing.T) {
	rec := &SubagentRunRecord{
		ID:               "sub-9",
		Name:             "worker",
		TaskKind:         "code",
		Status:           "completed",
		Step:             14,
		ToolCalls:        22,
		TokensUsed:       118500,
		MaxTokens:        120000,
		PromptTokens:     115000,
		CacheReadTokens:  92000,
		CompletionTokens: 3500,
	}
	got := FormatSubagentResult(rec)
	if !strings.Contains(got, "↑115.0k (92.0k cached) ↓3.5k") {
		t.Fatalf("expected cached token breakdown in result, got: %s", got)
	}
}
