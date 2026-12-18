package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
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
