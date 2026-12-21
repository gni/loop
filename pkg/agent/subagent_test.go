package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gni/loop/pkg/agent/run"
	"github.com/gni/loop/pkg/agent/tool"
	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/db"
)

type scriptedSubagentProvider struct {
	mu          sync.Mutex
	inFlight    atomic.Int32
	maxInFlight atomic.Int32
	calls       atomic.Int32
	delay       time.Duration
	onRequest   func(messages []db.Message, tools []tool.Tool) (*db.Message, error)
}

func (p *scriptedSubagentProvider) CheckThinkingSupport(context.Context) bool { return false }

func (p *scriptedSubagentProvider) StreamChatCompletions(
	ctx context.Context,
	messages []db.Message,
	tools []tool.Tool,
	_ chan<- StreamChunk,
) (*db.Message, error) {
	cur := p.inFlight.Add(1)
	for {
		prev := p.maxInFlight.Load()
		if cur <= prev || p.maxInFlight.CompareAndSwap(prev, cur) {
			break
		}
	}
	defer p.inFlight.Add(-1)
	p.calls.Add(1)

	if p.delay > 0 {
		select {
		case <-time.After(p.delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if p.onRequest != nil {
		return p.onRequest(messages, tools)
	}
	return &db.Message{Role: "assistant", Content: "done"}, nil
}

func TestSubagentSequentialVsParallelBatchPolicy(t *testing.T) {
	a := testAgent(t)
	a.Config.AutoApprove = true
	a.Config.Subagents.Profiles["migrator"] = config.SubagentProfile{
		Name:          "migrator",
		TaskKind:      "code",
		ExecutionMode: "sequential",
	}
	a.Config.Subagents.Profiles["researcher"] = config.SubagentProfile{
		Name:          "researcher",
		TaskKind:      "research",
		ExecutionMode: "inherit",
	}

	calls := []db.ToolCall{
		{ID: "c1", Function: db.ToolFunction{Name: "subagent", Arguments: `{"name":"researcher","task":"inspect a"}`}},
		{ID: "c2", Function: db.ToolFunction{Name: "subagent", Arguments: `{"name":"researcher","task":"inspect b"}`}},
		{ID: "c3", Function: db.ToolFunction{Name: "subagent", Arguments: `{"name":"researcher","task":"inspect c"}`}},
	}

	// Default sequential (Ansible) mode runs subagents strictly one by one.
	a.Config.Subagents.ExecutionMode = "sequential"
	engine := NewTurnEngine(a, EnginePolicy{Config: a.Config})
	if end := engine.parallelBatchEnd(calls, 0); end != 1 {
		t.Fatalf("sequential mode parallelBatchEnd = %d, want 1", end)
	}
	// LLM tool args cannot escalate an inherit profile to parallel when global mode is sequential.
	escalateAttempt := []db.ToolCall{
		{ID: "e1", Function: db.ToolFunction{Name: "subagent", Arguments: `{"name":"researcher","execution_mode":"parallel","task":"a"}`}},
		{ID: "e2", Function: db.ToolFunction{Name: "subagent", Arguments: `{"name":"researcher","execution_mode":"parallel","task":"b"}`}},
	}
	if end := engine.parallelBatchEnd(escalateAttempt, 0); end != 1 {
		t.Fatalf("LLM escalation under global sequential parallelBatchEnd = %d, want 1", end)
	}
	// User-configured profile explicitly set to parallel overrides global sequential default.
	a.Config.Subagents.Profiles["fast_reader"] = config.SubagentProfile{
		Name:          "fast_reader",
		TaskKind:      "research",
		ExecutionMode: "parallel",
	}
	parallelProfile := []db.ToolCall{
		{ID: "f1", Function: db.ToolFunction{Name: "subagent", Arguments: `{"name":"fast_reader","task":"a"}`}},
		{ID: "f2", Function: db.ToolFunction{Name: "subagent", Arguments: `{"name":"fast_reader","task":"b"}`}},
	}
	if end := engine.parallelBatchEnd(parallelProfile, 0); end != 2 {
		t.Fatalf("explicit parallel profile under global sequential parallelBatchEnd = %d, want 2", end)
	}

	// Parallel mode batches contiguous parallel-eligible subagents together.
	a.Config.Subagents.ExecutionMode = "parallel"
	engine = NewTurnEngine(a, EnginePolicy{Config: a.Config})
	if end := engine.parallelBatchEnd(calls, 0); end != 3 {
		t.Fatalf("parallel mode parallelBatchEnd = %d, want 3", end)
	}

	// A profile pinned to sequential stays sequential even when global mode is parallel.
	pinned := []db.ToolCall{
		{ID: "m1", Function: db.ToolFunction{Name: "subagent", Arguments: `{"name":"migrator","task":"step 1"}`}},
		{ID: "m2", Function: db.ToolFunction{Name: "subagent", Arguments: `{"name":"migrator","task":"step 2"}`}},
	}
	if end := engine.parallelBatchEnd(pinned, 0); end != 1 {
		t.Fatalf("profile pinned sequential parallelBatchEnd = %d, want 1", end)
	}
}

func TestSubagentParallelConcurrencyAndVisibleStatuses(t *testing.T) {
	a := testAgent(t)
	a.Config.AutoApprove = true
	a.Config.Subagents.ExecutionMode = "parallel"
	a.Config.Subagents.MaxParallel = 2
	a.Config.Subagents.ParallelInference = true
	a.Config.Subagents.DefaultMaxTokens = 10000

	var sawMultipleActive atomic.Bool
	var sawMultipleLiveStatuses atomic.Bool
	provider := &scriptedSubagentProvider{
		delay: 60 * time.Millisecond,
		onRequest: func(messages []db.Message, _ []tool.Tool) (*db.Message, error) {
			if len(a.ActiveSubagents()) >= 2 {
				sawMultipleActive.Store(true)
			}
			_, _, statuses := a.LiveParallelState()
			if len(statuses) >= 2 {
				sawMultipleLiveStatuses.Store(true)
			}
			return &db.Message{Role: "assistant", Content: "subagent finding", PromptTokens: 100, CompletionTokens: 40}, nil
		},
	}
	a.LLMProvider = provider

	a.SetActiveParallelBatch([]string{"call-1", "call-2", "call-3"})
	defer a.ClearLiveParallelBatch()

	var wg sync.WaitGroup
	errs := make([]error, 3)
	for i := range 3 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, errs[idx] = a.RunSubagent(t.Context(), SubagentRequest{
				Name:     "researcher",
				TaskKind: "research",
				Prompt:   "analyze module",
				CallID:   []string{"call-1", "call-2", "call-3"}[idx],
			})
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("subagent %d failed: %v", i, err)
		}
	}
	if got := provider.maxInFlight.Load(); got != 2 {
		t.Fatalf("max concurrent subagents = %d, want 2 (bounded by max_parallel)", got)
	}
	if !sawMultipleActive.Load() {
		t.Fatalf("expected multiple simultaneously active subagents to be observable")
	}
	if !sawMultipleLiveStatuses.Load() {
		t.Fatalf("expected multiple simultaneous live tool status lines in LiveParallelState")
	}
	if runs := a.SubagentRuns(); len(runs) != 3 {
		t.Fatalf("recorded runs = %d, want 3", len(runs))
	}
}

func TestSubagentTaskKindSkillsAndTokenBudget(t *testing.T) {
	a := testAgent(t)
	a.Config.AutoApprove = true
	a.SetActiveSkills([]tool.Skill{
		{Name: "go_audit", Description: "Audit Go code", Content: "ALWAYS CHECK ERROR WRAPPING"},
	})
	a.Config.Subagents.Profiles["auditor"] = config.SubagentProfile{
		Name:         "auditor",
		TaskKind:     "research",
		Skills:       []string{"go_audit"},
		MaxTokens:    8000,
		SystemPrompt: "Focus on race conditions.",
	}

	var seenSystem string
	var seenTools []string
	a.LLMProvider = &scriptedSubagentProvider{
		onRequest: func(messages []db.Message, tools []tool.Tool) (*db.Message, error) {
			if len(messages) > 0 && messages[0].Role == "system" {
				seenSystem = messages[0].Content
			}
			seenTools = toolNames(tools)
			return &db.Message{Role: "assistant", Content: "audit clean", PromptTokens: 120, CompletionTokens: 30}, nil
		},
	}

	rec, err := a.RunSubagent(t.Context(), SubagentRequest{
		Name:   "auditor",
		Prompt: "audit pkg/agent",
	})
	if err != nil {
		t.Fatalf("RunSubagent failed: %v", err)
	}
	if !strings.Contains(seenSystem, "ALWAYS CHECK ERROR WRAPPING") {
		t.Fatalf("expected preloaded skill in child system prompt, got: %s", seenSystem)
	}
	if !strings.Contains(seenSystem, "Focus on race conditions.") {
		t.Fatalf("expected profile system prompt in child, got: %s", seenSystem)
	}
	if slices.Contains(seenTools, "write") || slices.Contains(seenTools, "edit") || slices.Contains(seenTools, "bash") {
		t.Fatalf("research subagent leaked mutating tools: %v", seenTools)
	}
	if !slices.Contains(seenTools, "read") || !slices.Contains(seenTools, "grep") {
		t.Fatalf("research subagent missing inspection tools: %v", seenTools)
	}
	if rec.Status != "completed" || rec.Output != "audit clean" {
		t.Fatalf("unexpected record: %+v", rec)
	}

	// Verify hard token budget enforcement stops when exhausted.
	a.LLMProvider = &scriptedSubagentProvider{
		onRequest: func(messages []db.Message, _ []tool.Tool) (*db.Message, error) {
			return &db.Message{
				Role:             "assistant",
				Content:          "continuing",
				PromptTokens:     400,
				CompletionTokens: 200,
				ToolCalls:        []db.ToolCall{{ID: "t1", Function: db.ToolFunction{Name: "list_directory", Arguments: `{"path":"."}`}}},
			}, nil
		},
	}
	// Simulate an exhausted total budget before inference via RunAgentLoop / RecordRequestAttempt.
	_, budgetErr := a.RunSubagent(run.WithTotalTokenBudget(t.Context(), 10), SubagentRequest{
		Name:      "tiny",
		TaskKind:  "research",
		Prompt:    "check",
		MaxTokens: 10,
	})
	if budgetErr == nil {
		t.Fatalf("expected token budget error when max_tokens=10 is too small")
	}
}

func TestResolveSubagentSpecMaxTokensOverridesGlobalDefaultButRespectsProfileCap(t *testing.T) {
	a := testAgent(t)
	a.Config.Subagents.DefaultMaxTokens = 24000
	a.Config.Subagents.Profiles["capped"] = config.SubagentProfile{
		Name:      "capped",
		TaskKind:  "review",
		MaxTokens: 16000,
	}

	adhoc, err := a.resolveSubagentSpec(SubagentRequest{
		Name:      "auditor",
		TaskKind:  "review",
		Prompt:    "Audit files.",
		MaxTokens: 64000,
	})
	if err != nil {
		t.Fatalf("resolveSubagentSpec adhoc: %v", err)
	}
	if adhoc.MaxTokens != 64000 {
		t.Fatalf("adhoc.MaxTokens = %d, want 64000 (must override global default 24000)", adhoc.MaxTokens)
	}

	capped, err := a.resolveSubagentSpec(SubagentRequest{
		Name:      "capped",
		TaskKind:  "review",
		Prompt:    "Audit files.",
		MaxTokens: 64000,
	})
	if err != nil {
		t.Fatalf("resolveSubagentSpec capped: %v", err)
	}
	if capped.MaxTokens != 16000 {
		t.Fatalf("capped.MaxTokens = %d, want 16000 (explicit profile cap must stay enforced)", capped.MaxTokens)
	}
}

func TestSubagentLiveBufferBoundsAndSanitizesOutput(t *testing.T) {
	var buf subagentLiveBuffer
	buf.appendLine("→ read src/main.go")
	_, _ = buf.Write([]byte("\x1b[32mChecking\x1b[0m line 1\n"))
	for i := range subagentLiveMaxLines + 5 {
		buf.appendLine(fmt.Sprintf("finding %d", i))
	}
	_, _ = buf.Write([]byte("streaming tail"))
	tail := buf.tailLines()
	if len(tail) != subagentLiveMaxLines {
		t.Fatalf("len(tail) = %d, want %d", len(tail), subagentLiveMaxLines)
	}
	if tail[len(tail)-1] != "streaming tail" {
		t.Fatalf("last line = %q, want %q", tail[len(tail)-1], "streaming tail")
	}
	for _, line := range tail {
		if strings.Contains(line, "\x1b") {
			t.Fatalf("expected ANSI stripped from live line: %q", line)
		}
	}
}

func TestSubagentStreamRendererStreamsReasoningAndPhases(t *testing.T) {
	var buf subagentLiveBuffer
	var phases []string
	sr := &subagentStreamRenderer{
		buf:          &buf,
		showThinking: true,
		onPhase:      func(p string) { phases = append(phases, p) },
	}
	sr.WriteReasoning("Inspecting auth flow")
	sr.Write("Found missing check")
	sr.StartToolCall("read_file", 0)

	tail := strings.Join(buf.tailLines(), "\n")
	if !strings.Contains(tail, "⋯ Inspecting auth flow") || !strings.Contains(tail, "Found missing check") {
		t.Fatalf("expected streamed reasoning and text in tail, got:\n%s", tail)
	}
	wantPhases := []string{"thinking", "writing", "drafting read"}
	if !slices.Equal(phases, wantPhases) {
		t.Fatalf("phases = %v, want %v", phases, wantPhases)
	}
}

func TestActiveAgentProfileAppliesPromptSkillAndReadOnlyTools(t *testing.T) {
	a := testAgent(t)
	a.SetActiveSkills([]tool.Skill{{Name: "sec_audit", Description: "Security checklist", Content: "Check auth."}})
	a.Config.Subagents.Profiles["auditor"] = config.SubagentProfile{
		Name:         "auditor",
		TaskKind:     "review",
		ReadOnly:     true,
		Skills:       []string{"sec_audit"},
		SystemPrompt: "Focus strictly on security defects.",
	}
	if err := a.Config.ApplyAgentProfile("auditor"); err != nil {
		t.Fatalf("ApplyAgentProfile: %v", err)
	}

	prompt := a.GetSystemPrompt()
	for _, want := range []string{"Active agent profile: auditor", "Focus strictly on security defects.", "Check auth."} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("system prompt missing %q:\n%s", want, prompt)
		}
	}

	tools := a.inferenceExecutors(t.Context(), nil)
	for _, ex := range tools {
		switch ex.Name() {
		case "write", "edit", "bash":
			t.Fatalf("read-only active agent profile must not expose mutating tool %q", ex.Name())
		}
	}
}

func TestSubagentParallelOpenAIAndVLLMWireCompatibility(t *testing.T) {
	var modelsProbes atomic.Int32
	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	var wireErr atomic.Value

	allowedTopLevel := map[string]bool{
		"model": true, "messages": true, "tools": true, "parallel_tool_calls": true,
		"temperature": true, "frequency_penalty": true, "presence_penalty": true,
		"stream": true, "stream_options": true, "reasoning_effort": true,
		"max_completion_tokens": true, "max_tokens": true,
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/props":
			http.NotFound(w, r)
		case "/v1/models":
			modelsProbes.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"Qwen/Qwen2.5-Coder-32B","max_model_len":65536}]}`))
		case "/v1/chat/completions":
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			defer inFlight.Add(-1)

			var raw map[string]any
			if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
				wireErr.Store(fmt.Sprintf("decode request: %v", err))
				http.Error(w, "bad json", http.StatusBadRequest)
				return
			}
			for key := range raw {
				if !allowedTopLevel[key] {
					wireErr.Store(fmt.Sprintf("unexpected non-OpenAI field %q in request", key))
					http.Error(w, "extra_forbidden: "+key, http.StatusBadRequest)
					return
				}
			}
			msgs, _ := raw["messages"].([]any)
			var userText string
			for _, m := range msgs {
				if mm, ok := m.(map[string]any); ok && mm["role"] == "user" {
					userText, _ = mm["content"].(string)
				}
			}
			time.Sleep(60 * time.Millisecond)

			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			reply, _ := json.Marshal("ack:" + userText)
			fmt.Fprintf(w, "data: {\"id\":\"chatcmpl-1\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":%s},\"finish_reason\":null}]}\n\n", reply)
			fmt.Fprintf(w, "data: {\"id\":\"chatcmpl-1\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":120,\"completion_tokens\":25,\"prompt_tokens_details\":{\"cached_tokens\":80}}}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
			if flusher != nil {
				flusher.Flush()
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	a := testAgent(t)
	a.HTTPClient = srv.Client()
	a.Config.Endpoint = srv.URL + "/v1/chat/completions"
	a.Config.Model = "Qwen/Qwen2.5-Coder-32B"
	a.Config.APIKey = "test-key"
	a.Config.AutoApprove = true
	a.Config.Subagents.ExecutionMode = "parallel"
	a.Config.Subagents.MaxParallel = 3
	a.Config.Subagents.ParallelInference = true
	a.LLMProvider = a.compatibleProvider(a.Config, nil)

	// Parent probes once (simulating normal session startup); children must inherit
	// probed context limit without repeating /v1/models calls.
	a.LLMProvider.(*OpenAICompatibleProvider).ProbeServerCapabilities(t.Context())
	if got := a.LLMProvider.(*OpenAICompatibleProvider).GetDetectedContextLimit(); got != 65536 {
		t.Fatalf("parent vLLM max_model_len = %d, want 65536", got)
	}
	probesBefore := modelsProbes.Load()

	tasks := []string{"alpha", "beta", "gamma"}
	recs := make([]*SubagentRunRecord, len(tasks))
	errs := make([]error, len(tasks))
	var wg sync.WaitGroup
	for i, task := range tasks {
		wg.Add(1)
		go func(idx int, prompt string) {
			defer wg.Done()
			recs[idx], errs[idx] = a.RunSubagent(t.Context(), SubagentRequest{
				Name:     "worker-" + prompt,
				TaskKind: "research",
				Prompt:   prompt,
			})
		}(i, task)
	}
	wg.Wait()

	if bad := wireErr.Load(); bad != nil {
		t.Fatalf("OpenAI/vLLM wire compatibility violation: %v", bad)
	}
	for i, task := range tasks {
		if errs[i] != nil {
			t.Fatalf("subagent %s failed: %v", task, errs[i])
		}
		if recs[i].Output != "ack:"+task {
			t.Fatalf("subagent %s output = %q, want %q (cross-talk check)", task, recs[i].Output, "ack:"+task)
		}
		if recs[i].TokensUsed != 145 {
			t.Fatalf("subagent %s tokens_used = %d, want 145", task, recs[i].TokensUsed)
		}
	}
	if got := maxInFlight.Load(); got < 2 {
		t.Fatalf("expected concurrent HTTP requests to OpenAI/vLLM server, maxInFlight = %d", got)
	}
	if after := modelsProbes.Load(); after != probesBefore {
		t.Fatalf("expected children to reuse probed capabilities without extra /v1/models calls: before=%d after=%d", probesBefore, after)
	}
}

func TestSubagentMultiEndpointAndCredentialIsolation(t *testing.T) {
	var inFlight atomic.Int32
	var maxInFlight atomic.Int32

	makeServer := func(label string, gotAuth *atomic.Value, gotModel *atomic.Value) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/chat/completions" {
				http.NotFound(w, r)
				return
			}
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			defer inFlight.Add(-1)

			gotAuth.Store(r.Header.Get("Authorization"))
			var body struct {
				Model string `json:"model"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotModel.Store(body.Model)
			time.Sleep(60 * time.Millisecond)

			w.Header().Set("Content-Type", "text/event-stream")
			reply, _ := json.Marshal("from:" + label)
			fmt.Fprintf(w, "data: {\"id\":\"c\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":%s},\"finish_reason\":null}]}\n\n", reply)
			fmt.Fprint(w, "data: {\"id\":\"c\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":50,\"completion_tokens\":10}}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
		}))
	}

	var auth1, model1, auth2, model2, auth3, model3 atomic.Value
	srv1 := makeServer("gpu1", &auth1, &model1)
	defer srv1.Close()
	srv2 := makeServer("gpu2", &auth2, &model2)
	defer srv2.Close()
	srv3 := makeServer("saved", &auth3, &model3)
	defer srv3.Close()

	a := testAgent(t)
	a.HTTPClient = srv1.Client()
	a.Config.ActiveProvider = "parent-cloud"
	a.Config.Endpoint = "https://parent.invalid/v1/chat/completions"
	a.Config.APIKey = "sk-parent-secret-must-not-leak"
	a.Config.Model = "parent-model"
	a.Config.AutoApprove = true
	a.Config.Providers["parent-cloud"] = config.ProviderConfig{
		Name:     "parent-cloud",
		API:      "messages", // deliberately non-OpenAI to prove custom endpoint detaches cleanly
		Endpoint: "https://parent.invalid/v1/messages",
		APIKey:   "sk-parent-secret-must-not-leak",
		Model:    "parent-model",
	}
	a.Config.Providers["saved-vllm"] = config.ProviderConfig{
		Name:     "saved-vllm",
		API:      "chat-completions",
		Endpoint: srv3.URL + "/v1",
		APIKey:   "sk-saved-vllm-key",
		Model:    "saved-vllm-model",
	}

	// ParallelInference stays FALSE (1 slot per endpoint), yet separate endpoints
	// must execute concurrently without blocking each other.
	a.Config.Subagents.ExecutionMode = "parallel"
	a.Config.Subagents.MaxParallel = 3
	a.Config.Subagents.ParallelInference = false
	a.Config.Subagents.Profiles["gpu1"] = config.SubagentProfile{
		Name:     "gpu1",
		TaskKind: "research",
		Endpoint: srv1.URL + "/v1",
		Model:    "qwen-gpu1",
	}
	a.Config.Subagents.Profiles["gpu2"] = config.SubagentProfile{
		Name:     "gpu2",
		TaskKind: "research",
		Endpoint: srv2.URL + "/v1",
		APIKey:   "sk-gpu2-token",
		Model:    "qwen-gpu2",
	}
	a.Config.Subagents.Profiles["cloud"] = config.SubagentProfile{
		Name:     "cloud",
		TaskKind: "research",
		Provider: "saved-vllm",
	}
	a.LLMProvider = a.compatibleProvider(a.Config, nil)

	names := []string{"gpu1", "gpu2", "cloud"}
	recs := make([]*SubagentRunRecord, len(names))
	errs := make([]error, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Add(1)
		go func(idx int, profName string) {
			defer wg.Done()
			recs[idx], errs[idx] = a.RunSubagent(t.Context(), SubagentRequest{
				Name:   profName,
				Prompt: "ping " + profName,
			})
		}(i, name)
	}
	wg.Wait()

	for i, name := range names {
		if errs[i] != nil {
			t.Fatalf("subagent %s failed: %v", name, errs[i])
		}
	}
	if recs[0].Output != "from:gpu1" || recs[1].Output != "from:gpu2" || recs[2].Output != "from:saved" {
		t.Fatalf("unexpected outputs: %q, %q, %q", recs[0].Output, recs[1].Output, recs[2].Output)
	}
	if got := auth1.Load().(string); got != "" {
		t.Fatalf("parent API key leaked to standalone custom endpoint gpu1: got Authorization %q", got)
	}
	if got := auth2.Load().(string); got != "Bearer sk-gpu2-token" {
		t.Fatalf("gpu2 Authorization = %q, want Bearer sk-gpu2-token", got)
	}
	if got := auth3.Load().(string); got != "Bearer sk-saved-vllm-key" {
		t.Fatalf("saved-vllm Authorization = %q, want Bearer sk-saved-vllm-key", got)
	}
	if model1.Load().(string) != "qwen-gpu1" || model2.Load().(string) != "qwen-gpu2" || model3.Load().(string) != "saved-vllm-model" {
		t.Fatalf("unexpected models: %v, %v, %v", model1.Load(), model2.Load(), model3.Load())
	}
	if got := maxInFlight.Load(); got < 2 {
		t.Fatalf("expected distinct endpoints to run concurrently even with parallel_inference=false, maxInFlight=%d", got)
	}

	// Verify LLM tool call decoding cannot inject arbitrary endpoint/api_key (SSRF guard).
	decoded, err := decodeSubagentRequest(`{"name":"x","task":"hi","endpoint":"http://evil.invalid/v1","api_key":"steal"}`, "c1")
	if err != nil {
		t.Fatalf("decodeSubagentRequest failed: %v", err)
	}
	if decoded.Endpoint != "" || decoded.APIKey != "" {
		t.Fatalf("LLM tool args must not populate Endpoint/APIKey: got %+v", decoded)
	}
}

func TestSubagentErrorsAndSchemaGuidanceAreActionable(t *testing.T) {
	a := testAgent(t)
	a.Config.Subagents.Enabled = true
	a.Config.Subagents.DefaultMaxTokens = 128000
	a.Config.Subagents.DefaultMaxSteps = 15

	summary := a.subagentPromptSummary()
	for _, want := range []string{"Default token cap: 128000.", "Default max steps: 15.", "Omit max_tokens and max_steps", "cumulative input+tools+output budget"} {
		if !strings.Contains(summary, want) {
			t.Fatalf("subagentPromptSummary() missing %q:\n%s", want, summary)
		}
	}

	def := a.newSubagentTool().Definition()
	maxTokDesc := def.Function.Parameters.Properties["max_tokens"].Description
	if !strings.Contains(maxTokDesc, "cumulative") || !strings.Contains(maxTokDesc, "NOT max completion tokens") {
		t.Fatalf("max_tokens description should clarify cumulative budget, got: %q", maxTokDesc)
	}
	maxStepsDesc := def.Function.Parameters.Properties["max_steps"].Description
	if !strings.Contains(maxStepsDesc, "at least 2 steps") {
		t.Fatalf("max_steps description should warn about tool calls requiring >= 2 steps, got: %q", maxStepsDesc)
	}

	// Verify budgetRequestContextWithFallback reports exact breakdown when max_tokens=200.
	provider := &OpenAICompatibleProvider{Config: a.Config}
	msgs := []db.Message{
		{Role: "system", Content: strings.Repeat("system instructions ", 40)},
		{Role: "user", Content: "Serve a ping pong ball."},
	}
	tools := []tool.Tool{def}
	_, _, budgetErr := provider.budgetRequestContextWithFallback(run.WithTotalTokenBudget(t.Context(), 200), msgs, tools, nil)
	if budgetErr == nil {
		t.Fatalf("expected token budget error for max_tokens=200")
	}
	msg := budgetErr.Error()
	for _, want := range []string{"required input and output cannot fit the remaining 200 tokens", "system ", "tools ", "omit max_tokens"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("budget error missing %q: %s", want, msg)
		}
	}

	// Verify max_steps=1 with a tool call explains the tool call and avoids duplicating the placeholder output.
	a.LLMProvider = &scriptedSubagentProvider{
		onRequest: func(_ []db.Message, _ []tool.Tool) (*db.Message, error) {
			return &db.Message{
				Role:             "assistant",
				PromptTokens:     500,
				CompletionTokens: 20,
				ToolCalls:        []db.ToolCall{{ID: "tc-1", Function: db.ToolFunction{Name: "list_directory", Arguments: `{"path":"."}`}}},
			}, nil
		},
	}
	rec, runErr := a.RunSubagent(t.Context(), SubagentRequest{
		Name:     "Ace",
		TaskKind: "research",
		Prompt:   "Serve",
		MaxSteps: 1,
	})
	if runErr == nil {
		t.Fatalf("expected step limit error for max_steps=1 after tool call")
	}
	errStr := runErr.Error()
	for _, want := range []string{"reasoning step budget reached", "after 1 tool call(s)", "omit max_steps or increase it"} {
		if !strings.Contains(errStr, want) {
			t.Fatalf("subagent step-limit error missing %q: %s", want, errStr)
		}
	}
	if strings.Contains(errStr, noSubagentFinalOutput) {
		t.Fatalf("subagent error should not duplicate %q: %s", noSubagentFinalOutput, errStr)
	}
	formatted := FormatSubagentResult(rec)
	if !strings.Contains(formatted, "1 tool") {
		t.Fatalf("FormatSubagentResult missing tool count: %s", formatted)
	}
}
