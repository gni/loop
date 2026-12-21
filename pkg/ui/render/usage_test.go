package render

import (
	"bytes"
	"strings"
	"testing"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/domain/model"
	"github.com/gni/loop/pkg/ui/style"
)

func TestRenderStatsIncludesSessionContextSubagentsAndReadableTimings(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.ActiveProvider = "default"
	cfg.Model = "dev"
	cfg.Currency = "€"
	cr := 0.10
	if err := cfg.SetModelPricing("default:dev", model.Pricing{Input: 2.0, Output: 10.0, CacheRead: &cr}); err != nil {
		t.Fatalf("SetModelPricing: %v", err)
	}
	a := agent.NewAgentAt(cfg, "", nil, t.TempDir())
	if got := formatTimingDuration(65000); got != "1m 5s (65000ms)" {
		t.Fatalf("formatTimingDuration(65000) = %q, want %q", got, "1m 5s (65000ms)")
	}

	msgs := []db.Message{
		{Role: "user", Content: "Audit repo"},
		{
			Role:             "assistant",
			Provider:         "default",
			Model:            "dev",
			PromptTokens:     100_000,
			CompletionTokens: 10_000,
			CacheReadTokens:  60_000,
			Content:          "Running checks.",
			ToolCalls: []db.ToolCall{
				{ID: "c1", Function: db.ToolFunction{Name: "read", Arguments: `{"path":"a.go"}`}},
				{ID: "c2", Function: db.ToolFunction{Name: "bash", Arguments: `{"command":"go test"}`}},
			},
		},
		{Role: "tool", ToolCallID: "c1", Name: "read", Content: "ok"},
		{Role: "tool", ToolCallID: "c2", Name: "bash", Content: "fail", IsError: true},
	}

	var buf bytes.Buffer
	RenderStats(&buf, a, msgs, style.GetTheme("plain"))
	plain := style.StripAnsi(buf.String())

	for _, want := range []string{
		"LOOP DASHBOARD · USAGE, AGENTS, TOOLS & SESSIONS",
		"Session / Agent:",
		"profile: default",
		"Model / Modes:",
		"default:dev",
		"Context Window:",
		"2 tool call(s) (1 err)",
		"Totals (All Agents)",
		"cache hit: 60.0%",
		"Main Agent vs All Subagents",
		"Tools Called (2 total · main:2 · sub:0 · err:1)",
		"bash",
		"read",
		"err:1",
		"Timings",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("RenderStats output missing %q:\n%s", want, plain)
		}
	}
}

func TestCollectToolRollupCombinesMainAndSubagentCalls(t *testing.T) {
	mainMsgs := []db.Message{
		{Role: "user", Content: "go"},
		{Role: "assistant", ToolCalls: []db.ToolCall{{ID: "m1", Function: db.ToolFunction{Name: "read"}}}},
		{Role: "tool", ToolCallID: "m1", Name: "read"},
	}
	subRuns := []agent.SubagentRunRecord{
		{
			ID: "sub-1",
			Transcript: []db.Message{
				{Role: "assistant", ToolCalls: []db.ToolCall{
					{ID: "s1", Function: db.ToolFunction{Name: "read_file"}},
					{ID: "s2", Function: db.ToolFunction{Name: "grep"}},
				}},
				{Role: "tool", ToolCallID: "s2", Name: "grep", IsError: true},
			},
		},
		{
			ID:         "sub-2",
			ToolCalls:  3,
			ToolErrors: 1,
		},
	}
	r := collectToolRollup(mainMsgs, subRuns, nil)
	if r.mainCalls != 1 || r.subCalls != 5 || r.mainErrs != 0 || r.subErrs != 2 {
		t.Fatalf("unexpected rollup totals: %+v", r)
	}
	if len(r.items) == 0 || r.items[0].name != "read" || r.items[0].main != 1 || r.items[0].sub != 1 {
		t.Fatalf("expected normalized 'read' combined across main+sub, got %+v", r.items)
	}
}
