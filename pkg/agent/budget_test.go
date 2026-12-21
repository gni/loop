package agent

import (
	"strings"
	"testing"

	"github.com/gni/loop/pkg/agent/run"
	"github.com/gni/loop/pkg/agent/tool"
	filetool "github.com/gni/loop/pkg/agent/tool/file"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/domain/message"
)

func TestPromptMeasurementsAfterCompaction(t *testing.T) {
	a := testAgent(t)
	p := &OpenAICompatibleProvider{Config: a.Config}
	history := []db.Message{
		{Role: "user", Content: "Earlier task"},
		{Role: "assistant", Content: "Earlier reply", PromptTokens: 50000},
		{Role: "system", ContextKind: "summary", Content: "Summary", Usage: &message.Usage{}, CompactionTailMessages: 1},
		{Role: "assistant", Content: "Retained reply", PromptTokens: 51000},
		{Role: "user", Content: "Continue"},
	}
	if index, _, _ := p.calibratedHistoryPromptAnchor(history, 0, false); index != -1 {
		t.Errorf("used pre-compaction measurement at %d", index)
	}
	if total, _, estimated := a.GetGlobalTokenUsage(history, []string{}); !estimated || total >= 50000 {
		t.Errorf("display used an obsolete count of %d tokens", total)
	}
	history = append(history, db.Message{Role: "assistant", Model: a.Config.Model, Content: "Fresh reply", PromptTokens: 180})
	if index, measured, _ := p.calibratedHistoryPromptAnchor(history, 0, false); index != 5 || measured != 180 {
		t.Errorf("fresh anchor = %d, %d", index, measured)
	}
	if total, _, estimated := a.GetGlobalTokenUsage(history, []string{}); total != 180 || estimated {
		t.Errorf("expected a fresh measurement, got %d (estimated %v)", total, estimated)
	}
	history[5].Model = "another-model"
	if index, _, _ := p.calibratedHistoryPromptAnchor(history, 0, false); index != -1 {
		t.Errorf("used measurement from another model at %d", index)
	}
}

func TestBudgetAcceptsSameLengthTrim(t *testing.T) {
	p := &OpenAICompatibleProvider{}
	ctx := run.WithRequestBudget(t.Context(), 1024)
	history := []db.Message{
		{Role: "system", Content: "Instructions"},
		{Role: "user", Content: strings.Repeat("x", 4096)},
		{Role: "assistant", Content: "Prior response"},
		{Role: "user", Content: "Latest request"},
	}
	tools := []tool.Tool{filetool.NewReadTool().Definition()}
	got, budget, err := p.budgetRequestContextWithFallback(ctx, history, tools, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(history) || got[1].ContextKind != "runtime" || got[3].Content != "Latest request" {
		t.Fatalf("unexpected retained context: %d messages", len(got))
	}
	if budget.Output <= 0 || requestTokens(got)+EstimateToolSchemaTokens(tools)+budget.Output > 1024 {
		t.Fatal("trimmed request does not fit the budget")
	}
	if _, _, err := p.budgetRequestContextWithFallback(ctx, history[:2], tools, nil); err == nil {
		t.Fatal("expected an error when the required input alone exceeds the budget")
	}
}

func TestBudgetUsesMeasuredPrefixOnce(t *testing.T) {
	p := &OpenAICompatibleProvider{}
	history := []db.Message{
		{Role: "user", Content: "Earlier request"},
		{Role: "assistant", Content: "Reply", PromptTokens: 1200},
		{Role: "user", Content: "Follow-up"},
	}
	tools := []tool.Tool{filetool.NewReadTool().Definition()}
	if _, _, err := p.budgetRequestContextWithFallback(t.Context(), history, tools, nil); err != nil {
		t.Fatal(err)
	}
	if got, want := p.ContextBudgetSnapshot().Input, 1200+requestTokens(history[1:]); got != want {
		t.Fatalf("measured prefix plus tail = %d, want %d", got, want)
	}
}
