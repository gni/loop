package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/domain/model"
	"github.com/gni/loop/pkg/ui/style"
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

func TestSummarizeSessionUsageEstimatedPrefixCachingAndProviderScope(t *testing.T) {
	a := testAgent(t)
	a.Config.ActiveProvider = "default"
	a.Config.Model = "dev"
	a.Config.Providers["default"] = config.ProviderConfig{Name: "default", Endpoint: "https://api.example.com/v1", Model: "dev"}
	cr := 0.10
	if err := a.Config.SetModelPricing("default:dev", model.Pricing{Input: 2.0, Output: 10.0, CacheRead: &cr}); err != nil {
		t.Fatalf("SetModelPricing: %v", err)
	}

	// Simulate a 50-step coding session growing up to ~170k tokens where the server omitted usage.
	chunk := strings.Repeat("func verifyHostileWorkload(ctx context.Context) error { return nil }\n", 180) // ~12k chars (~3.2k BPE tok)
	msgs := []db.Message{
		{Role: "system", Content: "You are a coding assistant."},
		{Role: "user", Content: "Audit and update docs/hostile-workload-security.md."},
	}
	for i := range 50 {
		msgs = append(msgs,
			db.Message{
				Role:    "assistant",
				Content: fmt.Sprintf("Step %d analysis.", i),
				ToolCalls: []db.ToolCall{{
					ID:       fmt.Sprintf("call-%d", i),
					Function: db.ToolFunction{Name: "read", Arguments: fmt.Sprintf(`{"path":"file_%d.go"}`, i)},
				}},
			},
			db.Message{Role: "tool", ToolCallID: fmt.Sprintf("call-%d", i), Name: "read", Content: chunk},
		)
	}

	summary := a.SummarizeSessionUsage(msgs)
	cost, known := a.CalculateSessionCost(msgs)
	if !known || !summary.CostKnown || math.Abs(summary.Cost-cost) > 1e-12 {
		t.Fatalf("SummarizeSessionUsage=(%.6f,%v) != CalculateSessionCost=(%.6f,%v)", summary.Cost, summary.CostKnown, cost, known)
	}
	if !summary.Estimated {
		t.Fatal("expected summary.Estimated=true when provider omitted usage")
	}
	if summary.CacheRead == 0 {
		t.Fatalf("expected non-zero estimated cache reads across 50 steps, got %+v", summary)
	}
	// Without cache accounting, 50 steps averaging ~80k tokens (~4M tokens) at $2/1M would cost ~$8+.
	// With prefix cache at $0.10/1M, 170k uncached ($0.34) + ~4M cached ($0.40) + tiny output should stay well under $2.
	if summary.Cost >= 2.0 || summary.Cost <= 0.2 {
		t.Fatalf("estimated cached session cost out of realistic range: $%.4f (in=%d out=%d cache=%d)", summary.Cost, summary.Input, summary.Output, summary.CacheRead)
	}
	if len(summary.Breakdown) != 1 || !summary.Breakdown[0].CostKnown {
		t.Fatalf("expected 1 priced breakdown entry for provider-scoped default:dev, got %+v", summary.Breakdown)
	}
}

func TestStreamChatCompletionsSendsIncludeUsageAndParsesCacheTokens(t *testing.T) {
	cases := []struct {
		name      string
		usageJSON string
		wantIn    int
		wantOut   int
		wantCache int
	}{
		{
			name:      "openai_prompt_tokens_details",
			usageJSON: `{"prompt_tokens":170000,"completion_tokens":500,"prompt_tokens_details":{"cached_tokens":160000}}`,
			wantIn:    170000,
			wantOut:   500,
			wantCache: 160000,
		},
		{
			name:      "deepseek_prompt_cache_hit_tokens",
			usageJSON: `{"prompt_tokens":170000,"completion_tokens":500,"prompt_cache_hit_tokens":160000}`,
			wantIn:    170000,
			wantOut:   500,
			wantCache: 160000,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var sawIncludeUsage atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
					http.NotFound(w, r)
					return
				}
				var payload map[string]any
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				if so, ok := payload["stream_options"].(map[string]any); ok {
					if inc, ok := so["include_usage"].(bool); ok && inc {
						sawIncludeUsage.Store(true)
					}
				}
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n")
				fmt.Fprintf(w, "data: {\"choices\":[],\"usage\":%s}\n\n", tc.usageJSON)
				fmt.Fprint(w, "data: [DONE]\n\n")
			}))
			defer srv.Close()

			cfg := config.DefaultConfig()
			cfg.Endpoint = srv.URL + "/v1"
			cfg.ActiveProvider = "default"
			cfg.Model = "dev"
			cfg.Providers["default"] = config.ProviderConfig{Name: "default", Endpoint: cfg.Endpoint, Model: "dev"}
			cr := 0.10
			_ = cfg.SetModelPricing("default:dev", model.Pricing{Input: 2.0, Output: 10.0, CacheRead: &cr})

			prov := &OpenAICompatibleProvider{Config: cfg, HTTPClient: srv.Client()}
			chunks := make(chan StreamChunk, 16)
			msg, err := prov.StreamChatCompletions(context.Background(), []db.Message{{Role: "user", Content: "hi"}}, nil, chunks)
			if err != nil {
				t.Fatalf("StreamChatCompletions: %v", err)
			}
			if !sawIncludeUsage.Load() {
				t.Fatal("expected stream_options.include_usage=true by default on OpenAI-compatible stream")
			}
			if msg.PromptTokens != tc.wantIn || msg.CompletionTokens != tc.wantOut || msg.CacheReadTokens != tc.wantCache {
				t.Fatalf("got tokens (%d, %d, cache=%d), want (%d, %d, cache=%d)",
					msg.PromptTokens, msg.CompletionTokens, msg.CacheReadTokens, tc.wantIn, tc.wantOut, tc.wantCache)
			}
			// 10k uncached * $2/1M ($0.020) + 160k cached * $0.10/1M ($0.016) + 500 out * $10/1M ($0.005) = $0.041
			if msg.Cost == nil || math.Abs(*msg.Cost-0.041) > 1e-9 {
				t.Fatalf("got cost %v, want 0.041", msg.Cost)
			}
		})
	}
}

func TestStreamChatCompletionsFallsBackWhenStreamOptionsRejected(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		attempts.Add(1)
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		if _, has := payload["stream_options"]; has {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Unrecognized request argument supplied: stream_options"}}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	cfg := config.DefaultConfig()
	cfg.Endpoint = srv.URL + "/v1"
	cfg.Model = "dev"
	prov := &OpenAICompatibleProvider{Config: cfg, HTTPClient: srv.Client()}

	chunks := make(chan StreamChunk, 16)
	msg, err := prov.StreamChatCompletions(context.Background(), []db.Message{{Role: "user", Content: "hi"}}, nil, chunks)
	if err != nil || msg.Content != "ok" {
		t.Fatalf("first call after stream_options fallback = (%+v, %v), want ok", msg, err)
	}
	if got := attempts.Load(); got != 2 {
		t.Fatalf("expected 2 HTTP attempts on initial fallback, got %d", got)
	}
	// Second call should remember stream_options is unsupported and succeed in 1 attempt.
	msg, err = prov.StreamChatCompletions(context.Background(), []db.Message{{Role: "user", Content: "hi again"}}, nil, chunks)
	if err != nil || msg.Content != "ok" {
		t.Fatalf("second call = (%+v, %v), want ok", msg, err)
	}
	if got := attempts.Load(); got != 3 {
		t.Fatalf("expected cached stream_options opt-out (3 total attempts), got %d", got)
	}
}

func TestEstimateLivePromptCacheReadRespectsUncachedProvider(t *testing.T) {
	// Two consecutive measured turns with zero cache hits => do not assume caching.
	uncachedHistory := []db.Message{
		{Role: "user", Content: "one"},
		{Role: "assistant", Provider: "p", Model: "m", Content: "a1", PromptTokens: 10_000, CompletionTokens: 100},
		{Role: "user", Content: "two"},
		{Role: "assistant", Provider: "p", Model: "m", Content: "a2", PromptTokens: 20_000, CompletionTokens: 100},
	}
	if got := EstimateLivePromptCacheRead(uncachedHistory, 25_000, "p", "m"); got != 0 {
		t.Fatalf("expected 0 live cache read for provider reporting zero cache hits, got %d", got)
	}

	// Measured turn with cache hits => estimate previous prompt size as cached.
	cachedHistory := []db.Message{
		{Role: "user", Content: "one"},
		{Role: "assistant", Provider: "p", Model: "m", Content: "a1", PromptTokens: 10_000, CompletionTokens: 100},
		{Role: "user", Content: "two"},
		{Role: "assistant", Provider: "p", Model: "m", Content: "a2", PromptTokens: 20_000, CompletionTokens: 100, CacheReadTokens: 9_000},
	}
	if got := EstimateLivePromptCacheRead(cachedHistory, 25_000, "p", "m"); got != 20_000 {
		t.Fatalf("expected 20000 live cache read, got %d", got)
	}
}

func TestCompactionPreservesCumulativeSessionCostAndOutputTokens(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Concise summary of prior work.\"},\"finish_reason\":\"stop\"}]}\n\n")
		// Summary call: 20k input ($0.04) + 1k output ($0.01) = $0.05
		fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":20000,\"completion_tokens\":1000}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	a := testAgent(t)
	a.Config.Endpoint = srv.URL + "/v1"
	a.Config.ActiveProvider = "default"
	a.Config.Model = "dev"
	a.Config.ContextWindowLimit = 128_000
	a.Config.Providers["default"] = config.ProviderConfig{Name: "default", Endpoint: a.Config.Endpoint, Model: "dev"}
	cr := 0.10
	if err := a.Config.SetModelPricing("default:dev", model.Pricing{Input: 2.0, Output: 10.0, CacheRead: &cr}); err != nil {
		t.Fatalf("SetModelPricing: %v", err)
	}
	a.LLMProvider = &OpenAICompatibleProvider{Config: a.Config, HTTPClient: srv.Client()}

	// Add a subagent run ($0.10) to ensure compaction never double-counts subagents.
	a.subagentMu.Lock()
	a.subagentRuns = append(a.subagentRuns, &SubagentRunRecord{
		ID:               "sub-1",
		Name:             "audit",
		Provider:         "default",
		Model:            "dev",
		PromptTokens:     10_000,
		CompletionTokens: 8_000,
		Cost:             0.10,
	})
	a.subagentMu.Unlock()

	longReply := strings.Repeat("Detailed technical analysis of subsystem behavior and security boundaries. ", 80)
	msgs := []db.Message{
		{Role: "system", Content: "System instructions."},
	}
	// Mix of measured turns and omitted-usage turns before compaction.
	for i := range 12 {
		msgs = append(msgs, db.Message{Role: "user", Content: fmt.Sprintf("Task step %d: %s", i, longReply)})
		if i%2 == 0 {
			msgs = append(msgs, db.Message{
				Role:             "assistant",
				Provider:         "default",
				Model:            "dev",
				Content:          longReply,
				PromptTokens:     50_000,
				CompletionTokens: 2_000,
				CacheReadTokens:  40_000,
			})
		} else {
			// Omitted usage turn (estimated fallback).
			msgs = append(msgs, db.Message{
				Role:     "assistant",
				Provider: "default",
				Model:    "dev",
				Content:  longReply,
			})
		}
	}

	beforeSummary := a.SummarizeSessionUsage(msgs)
	beforeOut := a.GetSessionTotalCompletionTokens(msgs)
	if !beforeSummary.CostKnown || beforeSummary.Cost <= 0.3 {
		t.Fatalf("expected substantial pre-compaction cost, got %+v", beforeSummary)
	}

	// First compaction.
	compacted, err := a.CompressHistoryWithOutcome(context.Background(), &msgs, "", style.GetTheme("tokyo-night"), io.Discard)
	if err != nil || !compacted {
		t.Fatalf("first CompressHistoryWithOutcome = (%v, %v), want (true, nil)", compacted, err)
	}

	afterSummary := a.SummarizeSessionUsage(msgs)
	afterOut := a.GetSessionTotalCompletionTokens(msgs)
	// Summary call added $0.05 and 1000 output tokens; cumulative cost & output must NOT drop!
	if afterSummary.Cost < beforeSummary.Cost+0.04 {
		t.Fatalf("compaction dropped session cost: before=$%.4f, after=$%.4f (expected >= $%.4f)", beforeSummary.Cost, afterSummary.Cost, beforeSummary.Cost+0.05)
	}
	// Ensure subagent ($0.10) was not double-counted (allow small tolerance for kept estimated turn delta).
	if afterSummary.Cost > beforeSummary.Cost+0.09 {
		t.Fatalf("compaction over-counted session cost (possible subagent double-count): before=$%.4f, after=$%.4f", beforeSummary.Cost, afterSummary.Cost)
	}
	if afterOut < beforeOut+1000 {
		t.Fatalf("compaction dropped cumulative output tokens: before=%d, after=%d (expected >= %d)", beforeOut, afterOut, beforeOut+1000)
	}

	// Add more turns and compact a second time to verify multi-compaction preservation.
	for i := range 8 {
		msgs = append(msgs,
			db.Message{Role: "user", Content: fmt.Sprintf("Follow-up %d: %s", i, longReply)},
			db.Message{
				Role:             "assistant",
				Provider:         "default",
				Model:            "dev",
				Content:          longReply,
				PromptTokens:     30_000,
				CompletionTokens: 1_500,
				CacheReadTokens:  20_000,
			},
		)
	}
	beforeSecond := a.SummarizeSessionUsage(msgs)
	beforeSecondOut := a.GetSessionTotalCompletionTokens(msgs)

	compacted, err = a.CompressHistoryWithOutcome(context.Background(), &msgs, "", style.GetTheme("tokyo-night"), io.Discard)
	if err != nil || !compacted {
		t.Fatalf("second CompressHistoryWithOutcome = (%v, %v), want (true, nil)", compacted, err)
	}
	afterSecond := a.SummarizeSessionUsage(msgs)
	afterSecondOut := a.GetSessionTotalCompletionTokens(msgs)
	if afterSecond.Cost < beforeSecond.Cost+0.045 || afterSecond.Cost > beforeSecond.Cost+0.055 {
		t.Fatalf("second compaction cost mismatch: before=$%.4f, after=$%.4f (expected +$0.05)", beforeSecond.Cost, afterSecond.Cost)
	}
	if afterSecondOut != beforeSecondOut+1000 {
		t.Fatalf("second compaction output tokens = %d, want %d", afterSecondOut, beforeSecondOut+1000)
	}
}

func TestResumeReloadPreservesTokensAndCostAcrossCompaction(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Summary after compaction.\"},\"finish_reason\":\"stop\"}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10000,\"completion_tokens\":500}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	store, err := db.NewJSONLStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewJSONLStore: %v", err)
	}
	sessionID := db.NewUUID()

	newConfiguredAgent := func() *Agent {
		a := testAgent(t)
		a.Store = store
		a.Config.Endpoint = srv.URL + "/v1"
		a.Config.ActiveProvider = "default"
		a.Config.Model = "dev"
		a.Config.ContextWindowLimit = 128_000
		a.Config.Providers["default"] = config.ProviderConfig{Name: "default", Endpoint: a.Config.Endpoint, Model: "dev"}
		cr := 0.10
		_ = a.Config.SetModelPricing("default:dev", model.Pricing{Input: 2.0, Output: 10.0, CacheRead: &cr})
		a.LLMProvider = &OpenAICompatibleProvider{Config: a.Config, HTTPClient: srv.Client()}
		return a
	}

	a1 := newConfiguredAgent()
	body := strings.Repeat("Detailed session history text for compaction test. ", 100)
	msgs := []db.Message{{Role: "system", Content: "System prompt."}}
	for i := range 12 {
		msgs = append(msgs,
			db.Message{Role: "user", Content: fmt.Sprintf("Turn %d: %s", i, body)},
			db.Message{
				Role:             "assistant",
				Provider:         "default",
				Model:            "dev",
				Content:          body,
				PromptTokens:     40_000,
				CompletionTokens: 1_500,
				CacheReadTokens:  30_000,
			},
		)
	}
	if err := a1.CheckpointSession(context.Background(), sessionID, msgs); err != nil {
		t.Fatalf("CheckpointSession: %v", err)
	}
	compacted, err := a1.CompressHistoryWithOutcome(context.Background(), &msgs, sessionID, style.GetTheme("tokyo-night"), io.Discard)
	if err != nil || !compacted {
		t.Fatalf("CompressHistoryWithOutcome = (%v, %v), want (true, nil)", compacted, err)
	}
	// Append one post-compaction turn saved via SaveMessage.
	postUser := db.Message{Role: "user", Content: "Post-compaction question."}
	postAsst := db.Message{
		Role:             "assistant",
		Provider:         "default",
		Model:            "dev",
		Content:          "Post-compaction reply.",
		PromptTokens:     12_000,
		CompletionTokens: 400,
		CacheReadTokens:  8_000,
	}
	msgs = append(msgs, postUser, postAsst)
	if err := a1.SaveMessage(sessionID, postUser); err != nil {
		t.Fatalf("SaveMessage user: %v", err)
	}
	if err := a1.SaveMessage(sessionID, postAsst); err != nil {
		t.Fatalf("SaveMessage assistant: %v", err)
	}

	wantSummary := a1.SummarizeSessionUsage(msgs)
	wantOut := a1.GetSessionTotalCompletionTokens(msgs)
	wantPrompt, _, wantEst := a1.GetGlobalTokenUsage(msgs, nil)

	// Simulate fresh process /resume on a brand-new Agent reading from disk.
	a2 := newConfiguredAgent()
	reloaded, err := a2.LoadSessionMessages(sessionID)
	if err != nil {
		t.Fatalf("LoadSessionMessages: %v", err)
	}
	gotSummary := a2.SummarizeSessionUsage(reloaded)
	gotOut := a2.GetSessionTotalCompletionTokens(reloaded)
	gotPrompt, _, gotEst := a2.GetGlobalTokenUsage(reloaded, nil)

	if math.Abs(gotSummary.Cost-wantSummary.Cost) > 1e-9 || !gotSummary.CostKnown {
		t.Fatalf("resumed cost = (%.6f, %v), want (%.6f, true)", gotSummary.Cost, gotSummary.CostKnown, wantSummary.Cost)
	}
	if gotSummary.Input != wantSummary.Input || gotSummary.Output != wantSummary.Output || gotSummary.CacheRead != wantSummary.CacheRead {
		t.Fatalf("resumed usage = (%d,%d,%d), want (%d,%d,%d)",
			gotSummary.Input, gotSummary.Output, gotSummary.CacheRead,
			wantSummary.Input, wantSummary.Output, wantSummary.CacheRead)
	}
	if gotOut != wantOut {
		t.Fatalf("resumed cumulative output tokens = %d, want %d", gotOut, wantOut)
	}
	if gotPrompt != wantPrompt || gotEst != wantEst {
		t.Fatalf("resumed active prompt = (%d, est=%v), want (%d, est=%v)", gotPrompt, gotEst, wantPrompt, wantEst)
	}
}

func TestSummarizeSessionUsageIncludesSystemToolsAndRetainsThemAfterCompaction(t *testing.T) {
	a := testAgent(t)
	a.Config.ActiveProvider = "default"
	a.Config.Model = "dev"
	a.Config.Providers["default"] = config.ProviderConfig{Name: "default", Endpoint: "https://api.example.com/v1", Model: "dev"}
	cr := 0.10
	_ = a.Config.SetModelPricing("default:dev", model.Pricing{Input: 2.0, Output: 10.0, CacheRead: &cr})

	toolTokens := a.estimateActiveToolSchemaTokens(nil)
	if toolTokens <= 0 {
		t.Fatalf("expected positive active tool schema tokens, got %d", toolTokens)
	}

	sysMsg := db.Message{Role: "system", Content: strings.Repeat("System prompt rule. ", 200)}
	userMsg := db.Message{Role: "user", Content: "Explain the architecture."}
	slashMsg := db.Message{Role: "user", Content: "[user manually executed slash command: /tokens]"}
	asstMsg := db.Message{Role: "assistant", Content: "Here is the architecture."}

	sysTokens := estimateDisplayMessageTokensFor(sysMsg, false)
	userTokens := estimateDisplayMessageTokensFor(userMsg, false)

	// Estimated prompt must equal system + active tool schemas + user (excluding manual slash logs).
	msgs := []db.Message{sysMsg, slashMsg, userMsg, asstMsg}
	summary := a.SummarizeSessionUsage(msgs)
	wantInput := sysTokens + toolTokens + userTokens
	if summary.Input != wantInput {
		t.Fatalf("estimated input = %d, want %d (sys=%d tools=%d user=%d)", summary.Input, wantInput, sysTokens, toolTokens, userTokens)
	}

	// After compaction, a post-compaction estimated turn must retain BOTH system prompt
	// and active tool schemas, and must NOT inherit pre-compaction PromptTokens or cache hits
	// from retained tail assistant turns inside CompactionTailMessages.
	summaryMsg := db.Message{
		Role:                   "user",
		ContextKind:            "summary",
		Content:                "[System: Below is a summary of earlier conversation history:\nDone.]",
		CompactionTailMessages: 2,
	}
	keptUser := db.Message{Role: "user", Content: "Earlier question."}
	keptAsst := db.Message{
		Role:             "assistant",
		Provider:         "default",
		Model:            "dev",
		Content:          "Earlier answer.",
		PromptTokens:     150_000,
		CompletionTokens: 500,
		CacheReadTokens:  140_000,
	}
	postUser := db.Message{Role: "user", Content: "Follow-up after compaction."}
	postAsst := db.Message{Role: "assistant", Provider: "default", Model: "dev", Content: "Post-compaction reply."}

	compacted := []db.Message{sysMsg, summaryMsg, keptUser, keptAsst, postUser}
	if cacheHit := a.estimateLivePromptCacheRead(compacted, nil, 8_000, "default", "dev"); cacheHit != 0 {
		t.Fatalf("first turn after compaction must not assume cache hit from pre-compaction tail, got %d", cacheHit)
	}

	compacted = append(compacted, postAsst)
	postSummary := a.SummarizeSessionUsage(compacted)
	wantPostAsstIn := sysTokens + toolTokens +
		estimateDisplayMessageTokensFor(summaryMsg, false) +
		estimateDisplayMessageTokensFor(keptUser, false) +
		estimateDisplayMessageTokensFor(keptAsst, false) +
		estimateDisplayMessageTokensFor(postUser, false)
	wantTotalIn := 150_000 + wantPostAsstIn
	if postSummary.Input != wantTotalIn {
		t.Fatalf("post-compaction total input = %d, want %d (kept=150000 + postAsst=%d)", postSummary.Input, wantTotalIn, wantPostAsstIn)
	}
	// keptAsst retains its pre-compaction recorded CacheReadTokens (140000);
	// the estimated post-compaction turn must add 0 cache reads across the boundary.
	if postSummary.CacheRead != 140_000 {
		t.Fatalf("post-compaction total cache read = %d, want 140000 (0 from post-compaction turn)", postSummary.CacheRead)
	}
}

func TestSummarizeSessionUsagePartialUsageAndHiddenReasoningOutput(t *testing.T) {
	a := testAgent(t)
	a.Config.ActiveProvider = "default"
	a.Config.Model = "dev"
	_ = a.Config.SetModelPricing("default:dev", model.Pricing{Input: 2.0, Output: 10.0})

	msgs := []db.Message{
		{Role: "system", Content: "System."},
		{Role: "user", Content: "Step 1"},
		// Server returned only prompt_tokens, omitted completion_tokens.
		{Role: "assistant", Provider: "default", Model: "dev", Content: strings.Repeat("reply ", 50), PromptTokens: 12_000},
		{Role: "user", Content: "Step 2"},
		// Server returned only completion_tokens, omitted prompt_tokens.
		{Role: "assistant", Provider: "default", Model: "dev", Content: "ok", CompletionTokens: 321},
		{Role: "user", Content: "Step 3"},
		// Hidden-reasoning turn with empty visible text/reasoning but exact server usage.
		{Role: "assistant", Provider: "default", Model: "dev", PromptTokens: 15_000, CompletionTokens: 450},
	}

	summary := a.SummarizeSessionUsage(msgs)
	if !summary.Estimated {
		t.Fatal("expected summary.Estimated=true when turns omit half of usage")
	}
	wantStep1Out := DisplayTokensFromChars(messageContentChars(msgs[2], true))
	wantOut := wantStep1Out + 321 + 450
	if summary.Output != wantOut {
		t.Fatalf("summary.Output = %d, want %d", summary.Output, wantOut)
	}
	if gotOut := a.GetSessionTotalCompletionTokens(msgs); gotOut != wantOut {
		t.Fatalf("GetSessionTotalCompletionTokens = %d, want %d", gotOut, wantOut)
	}
	// Step 2's estimated prompt anchors to Step 1's measured 12_000 + delta (> 12_000).
	if summary.Input <= 12_000+12_000+15_000 {
		t.Fatalf("expected Step 2 input to anchor to Step 1 measured prompt (12000+delta), got total input=%d", summary.Input)
	}
}

func TestStreamChatCompletionsAnthropicAndResponsesUsageSchemas(t *testing.T) {
	cases := []struct {
		name           string
		usageJSON      string
		wantPrompt     int
		wantCompletion int
		wantCacheRead  int
		wantCacheWrite int
	}{
		{
			name:           "anthropic_exclusive_input_tokens_proxy",
			usageJSON:      `{"input_tokens":500,"output_tokens":300,"cache_read_input_tokens":120000,"cache_creation_input_tokens":2000}`,
			wantPrompt:     122500,
			wantCompletion: 300,
			wantCacheRead:  120000,
			wantCacheWrite: 2000,
		},
		{
			name:           "responses_input_tokens_details_proxy",
			usageJSON:      `{"input_tokens":80000,"output_tokens":400,"input_tokens_details":{"cached_tokens":65000}}`,
			wantPrompt:     80000,
			wantCompletion: 400,
			wantCacheRead:  65000,
			wantCacheWrite: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"done\"},\"finish_reason\":\"stop\"}]}\n\n")
				fmt.Fprintf(w, "data: {\"choices\":[],\"usage\":%s}\n\n", tc.usageJSON)
				fmt.Fprint(w, "data: [DONE]\n\n")
			}))
			defer srv.Close()

			cfg := config.DefaultConfig()
			cfg.Endpoint = srv.URL + "/v1"
			cfg.ActiveProvider = "default"
			cfg.Model = "dev"
			prov := &OpenAICompatibleProvider{Config: cfg, HTTPClient: srv.Client()}

			chunks := make(chan StreamChunk, 16)
			msg, err := prov.StreamChatCompletions(context.Background(), []db.Message{{Role: "user", Content: "hi"}}, nil, chunks)
			if err != nil {
				t.Fatalf("StreamChatCompletions: %v", err)
			}
			if msg.PromptTokens != tc.wantPrompt || msg.CompletionTokens != tc.wantCompletion ||
				msg.CacheReadTokens != tc.wantCacheRead || msg.CacheWriteTokens != tc.wantCacheWrite {
				t.Fatalf("got (in=%d out=%d cr=%d cw=%d), want (in=%d out=%d cr=%d cw=%d)",
					msg.PromptTokens, msg.CompletionTokens, msg.CacheReadTokens, msg.CacheWriteTokens,
					tc.wantPrompt, tc.wantCompletion, tc.wantCacheRead, tc.wantCacheWrite)
			}
		})
	}
}

func TestSubagentOmittedUsageBackfilledIntoSessionTotals(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		// Omit usage completely to test transcript-based subagent backfill.
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Subagent audit complete with findings.\"},\"finish_reason\":\"stop\"}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	a := testAgent(t)
	a.Config.Endpoint = srv.URL + "/v1"
	a.Config.ActiveProvider = "default"
	a.Config.Model = "dev"
	a.Config.Providers["default"] = config.ProviderConfig{Name: "default", Endpoint: a.Config.Endpoint, Model: "dev"}
	_ = a.Config.SetModelPricing("default:dev", model.Pricing{Input: 2.0, Output: 10.0})
	a.LLMProvider = &OpenAICompatibleProvider{Config: a.Config, HTTPClient: srv.Client()}

	rec, err := a.RunSubagent(context.Background(), SubagentRequest{
		Name:   "auditor",
		Prompt: "Inspect token handling.",
	})
	if err != nil {
		t.Fatalf("RunSubagent: %v", err)
	}
	if rec.PromptTokens <= 0 || rec.CompletionTokens <= 0 || !rec.Estimated {
		t.Fatalf("expected backfilled estimated subagent tokens, got in=%d out=%d est=%v", rec.PromptTokens, rec.CompletionTokens, rec.Estimated)
	}
	summary := a.SummarizeSessionUsage(nil)
	if summary.Input != rec.PromptTokens || summary.Output != rec.CompletionTokens || !summary.Estimated || !summary.CostKnown || summary.Cost <= 0 {
		t.Fatalf("SummarizeSessionUsage missed backfilled subagent usage: %+v", summary)
	}
	if gotOut := a.GetSessionTotalCompletionTokens(nil); gotOut != rec.CompletionTokens {
		t.Fatalf("GetSessionTotalCompletionTokens = %d, want subagent output %d", gotOut, rec.CompletionTokens)
	}
}
