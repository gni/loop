package agent

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/gni/loop/pkg/agent/tool"
	filetool "github.com/gni/loop/pkg/agent/tool/file"
	"github.com/gni/loop/pkg/config"
	domaintool "github.com/gni/loop/pkg/domain/tool"
	transporthttp "github.com/gni/loop/pkg/transport/http"
)

type callAwareToolExecutor interface {
	ExecuteForCall(ctx tool.AgentContext, callID, arguments string) (tool.ToolResult, error)
}

type subagentTool struct {
	parent *Agent
}

func (a *Agent) newSubagentTool() tool.ToolExecutor {
	return &subagentTool{parent: a}
}

func (t *subagentTool) Name() string { return "subagent" }

func (t *subagentTool) Definition() tool.Tool {
	return tool.NewFunctionTool(
		"subagent",
		"Delegate a bounded task to a configurable subagent. Runs sequentially (Ansible turn-by-turn) or in parallel according to subagent config. Call multiple times in one turn to fan out.",
		map[string]tool.SchemaProp{
			"name":             tool.StringProp("Saved subagent profile name or ad-hoc role name (e.g. 'researcher', 'reviewer', 'backend')."),
			"task":             tool.StringProp("Clear, bounded objective and expected deliverable for the subagent."),
			"task_kind":        {Type: "string", Description: "Task capability preset (defaults to code): research (read-only), code (edit/write/bash), review (read-only), verify (read/bash), custom.", Enum: config.SubagentTaskKinds()},
			"execution_mode":   {Type: "string", Description: "Optional mode override: inherit, sequential, or parallel.", Enum: config.ProfileExecutionModes()},
			"skills":           {Type: "array", Description: "Optional registered skill names to preload into this subagent.", Items: &tool.SchemaProp{Type: "string"}},
			"tools":            {Type: "array", Description: "Optional explicit tool allowlist for custom task kinds.", Items: &tool.SchemaProp{Type: "string"}},
			"max_tokens":       tool.NumberProp("Optional total cumulative token budget across ALL steps (system prompt + tool schemas + input + output + safety headroom), NOT max completion tokens per reply. Omit to inherit the configured default; small values like 200 fail immediately."),
			"max_steps":        tool.NumberProp("Optional maximum LLM turns for this subagent run. Calling any tool requires at least 2 steps to return a final answer. Omit to inherit the configured default."),
			"timeout":          tool.NumberProp("Optional timeout in seconds."),
			"model":            tool.StringProp("Optional model override."),
			"provider":         tool.StringProp("Optional saved /provider name to route this subagent to a specific endpoint."),
			"reasoning_effort": tool.StringProp("Optional reasoning effort override (off, low, medium, high, max)."),
			"system_prompt":    tool.StringProp("Optional focused role instructions for an ad-hoc subagent."),
			"read_only":        domaintool.BoolProp("Force read-only workspace access."),
		},
		"task",
	)
}

type subagentArgs struct {
	Name            string   `json:"name"`
	Profile         string   `json:"profile"`
	Task            string   `json:"task"`
	Prompt          string   `json:"prompt"`
	TaskKind        string   `json:"task_kind"`
	Kind            string   `json:"kind"`
	ExecutionMode   string   `json:"execution_mode"`
	Mode            string   `json:"mode"`
	Skills          []string `json:"skills"`
	SkillNames      []string `json:"skill_names"`
	Tools           []string `json:"tools"`
	MaxTokens       float64  `json:"max_tokens"`
	MaxSteps        float64  `json:"max_steps"`
	Timeout         float64  `json:"timeout"`
	Model           string   `json:"model"`
	Provider        string   `json:"provider"`
	ReasoningEffort string   `json:"reasoning_effort"`
	SystemPrompt    string   `json:"system_prompt"`
	ReadOnly        *bool    `json:"read_only"`
}

func decodeSubagentRequest(arguments, callID string) (SubagentRequest, error) {
	var args subagentArgs
	if err := tool.ParseToolArguments(arguments, &args, func(s string) { args.Task = s }); err != nil {
		return SubagentRequest{}, err
	}
	maxTokens, err := domaintool.IntegerArgument("max_tokens", args.MaxTokens)
	if err != nil {
		return SubagentRequest{}, err
	}
	maxSteps, err := domaintool.IntegerArgument("max_steps", args.MaxSteps)
	if err != nil {
		return SubagentRequest{}, err
	}
	timeout, err := domaintool.IntegerArgument("timeout", args.Timeout)
	if err != nil {
		return SubagentRequest{}, err
	}
	skills := args.Skills
	if len(skills) == 0 {
		skills = args.SkillNames
	}
	return SubagentRequest{
		Name:            tool.FirstNonEmpty(args.Name, args.Profile),
		Prompt:          strings.TrimSpace(tool.FirstNonEmpty(args.Task, args.Prompt)),
		TaskKind:        tool.FirstNonEmpty(args.TaskKind, args.Kind),
		ExecutionMode:   tool.FirstNonEmpty(args.ExecutionMode, args.Mode),
		Skills:          skills,
		Tools:           args.Tools,
		MaxTokens:       maxTokens,
		MaxSteps:        maxSteps,
		Timeout:         timeout,
		Model:           args.Model,
		Provider:        args.Provider,
		ReasoningEffort: args.ReasoningEffort,
		SystemPrompt:    args.SystemPrompt,
		ReadOnly:        args.ReadOnly,
		CallID:          callID,
	}, nil
}

func (t *subagentTool) ExecutionPolicy(arguments string) domaintool.ExecutionPolicy {
	policy := domaintool.ExecutionPolicy{RequiresApproval: true}
	if t == nil || t.parent == nil {
		return policy
	}
	req, err := decodeSubagentRequest(arguments, "")
	if err != nil {
		return policy
	}
	spec, err := t.parent.resolveSubagentSpec(req)
	if err != nil {
		return policy
	}
	policy.Parallel = spec.ExecutionMode == "parallel"
	if spec.ReadOnly {
		policy.ReadOnly = true
		policy.RequiresApproval = false
	}
	return policy
}

func (t *subagentTool) Execute(ctx tool.AgentContext, arguments string) (string, error) {
	res, err := t.ExecuteForCall(ctx, "", arguments)
	return res.Output, err
}

func (t *subagentTool) ExecuteResult(ctx tool.AgentContext, arguments string) (tool.ToolResult, error) {
	return t.ExecuteForCall(ctx, "", arguments)
}

func (t *subagentTool) ExecuteForCall(ctx tool.AgentContext, callID, arguments string) (tool.ToolResult, error) {
	if ctx != nil {
		if err := ctx.Context().Err(); err != nil {
			return tool.ToolResult{IsError: true}, err
		}
	}
	req, err := decodeSubagentRequest(arguments, callID)
	if err != nil {
		return tool.ToolResult{IsError: true}, err
	}
	runCtx := t.parent.Context()
	if ctx != nil && ctx.Context() != nil {
		runCtx = ctx.Context()
	}
	rec, runErr := t.parent.RunSubagent(runCtx, req)
	out := FormatSubagentResult(rec)
	structured, _ := json.Marshal(struct {
		ID         string `json:"id,omitempty"`
		Name       string `json:"name,omitempty"`
		TaskKind   string `json:"task_kind,omitempty"`
		Mode       string `json:"execution_mode,omitempty"`
		Status     string `json:"status,omitempty"`
		Steps      int    `json:"steps,omitempty"`
		TokensUsed int    `json:"tokens_used,omitempty"`
		MaxTokens  int    `json:"max_tokens,omitempty"`
	}{
		ID:         safeRecField(rec, func(r *SubagentRunRecord) string { return r.ID }),
		Name:       safeRecField(rec, func(r *SubagentRunRecord) string { return r.Name }),
		TaskKind:   safeRecField(rec, func(r *SubagentRunRecord) string { return r.TaskKind }),
		Mode:       safeRecField(rec, func(r *SubagentRunRecord) string { return r.ExecutionMode }),
		Status:     safeRecField(rec, func(r *SubagentRunRecord) string { return r.Status }),
		Steps:      safeRecInt(rec, func(r *SubagentRunRecord) int { return r.Step }),
		TokensUsed: safeRecInt(rec, func(r *SubagentRunRecord) int { return r.TokensUsed }),
		MaxTokens:  safeRecInt(rec, func(r *SubagentRunRecord) int { return r.MaxTokens }),
	})
	return tool.ToolResult{
		Output:     out,
		Structured: structured,
		IsError:    runErr != nil,
		Evidence:   t.parent.subagentEvidence(rec, runErr),
	}, runErr
}

func safeRecField(rec *SubagentRunRecord, fn func(*SubagentRunRecord) string) string {
	if rec == nil {
		return ""
	}
	return fn(rec)
}

func safeRecInt(rec *SubagentRunRecord, fn func(*SubagentRunRecord) int) int {
	if rec == nil {
		return 0
	}
	return fn(rec)
}

type inspectSubagentArgs struct {
	RunID string `json:"run_id"`
	ID    string `json:"id"`
	Name  string `json:"name"`
}

func (a *Agent) newInspectSubagentTool() tool.ToolExecutor {
	return domaintool.FuncTool[inspectSubagentArgs]{
		Def: tool.NewFunctionTool(
			"inspect_subagent",
			"List configured subagent profiles and recent runs, or inspect the detailed transcript of a specific subagent run_id.",
			map[string]tool.SchemaProp{
				"run_id": tool.StringProp("Optional subagent run ID (e.g. 'sub-1') or name to inspect its full transcript."),
			},
		),
		Fallback: func(in *inspectSubagentArgs, raw string) { in.RunID = raw },
		Run: func(_ tool.AgentContext, in inspectSubagentArgs) (string, error) {
			target := strings.TrimSpace(tool.FirstNonEmpty(in.RunID, in.ID, in.Name))
			if target != "" {
				rec, ok := a.GetSubagentRun(target)
				if !ok {
					return "", fmt.Errorf("subagent run %q not found", target)
				}
				return FormatSubagentTranscriptIn(rec, a.LiveSettings().Currency), nil
			}
			return formatSubagentsOverview(a), nil
		},
	}
}

func formatSubagentsOverview(a *Agent) string {
	cfg := a.SubagentsConfig()
	var b strings.Builder
	fmt.Fprintf(&b, "Subagents: %s (max_parallel=%d, parallel_inference=%t, max_depth=%d, default_max_tokens=%d, default_max_steps=%d)\n",
		cfg.ExecutionMode, cfg.MaxParallel, cfg.ParallelInference, cfg.MaxDepth, cfg.DefaultMaxTokens, cfg.DefaultMaxSteps)
	if len(cfg.Profiles) > 0 {
		b.WriteString("\nProfiles:\n")
		for _, name := range slices.Sorted(maps.Keys(cfg.Profiles)) {
			p := cfg.Profiles[name]
			fmt.Fprintf(&b, "- %s: kind=%s mode=%s max_tokens=%d max_steps=%d skills=%v",
				name, p.TaskKind, p.ExecutionMode, p.MaxTokens, p.MaxSteps, p.Skills)
			if p.Provider != "" {
				fmt.Fprintf(&b, " provider=%s", p.Provider)
			}
			if p.Endpoint != "" {
				fmt.Fprintf(&b, " endpoint=%s", transporthttp.RedactURL(p.Endpoint))
			}
			if p.Model != "" {
				fmt.Fprintf(&b, " model=%s", p.Model)
			}
			if p.Description != "" {
				fmt.Fprintf(&b, " - %s", p.Description)
			}
			b.WriteByte('\n')
		}
	}
	runs := a.SubagentRuns()
	if len(runs) > 0 {
		b.WriteString("\nRecent runs:\n")
		for _, r := range runs {
			fmt.Fprintf(&b, "- %s (%s, %s): %s · %d steps · ~%d tok\n",
				r.ID, r.Name, r.TaskKind, r.Status, r.Step, r.TokensUsed)
		}
	}
	return strings.TrimSpace(b.String())
}

func FormatSubagentTranscript(rec SubagentRunRecord) string {
	return FormatSubagentTranscriptIn(rec, "")
}

func FormatSubagentTranscriptIn(rec SubagentRunRecord, currency string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Subagent run %s (%s)\n", rec.ID, rec.Name)
	fmt.Fprintf(&b, "kind=%s mode=%s status=%s steps=%d tokens=%d/%d duration=%s\n",
		rec.TaskKind, rec.ExecutionMode, rec.Status, rec.Step, rec.TokensUsed, rec.MaxTokens, rec.Duration.Round(time.Millisecond))
	if len(rec.Skills) > 0 {
		fmt.Fprintf(&b, "skills=%s\n", strings.Join(rec.Skills, ", "))
	}
	if rec.Provider != "" {
		fmt.Fprintf(&b, "provider=%s\n", rec.Provider)
	}
	if rec.Endpoint != "" {
		fmt.Fprintf(&b, "endpoint=%s\n", rec.Endpoint)
	}
	if rec.Model != "" {
		fmt.Fprintf(&b, "model=%s\n", rec.Model)
	}
	if rec.Cost > 0 {
		fmt.Fprintf(&b, "cost=%s\n", config.FormatMoney(currency, rec.Cost, 4))
	}
	if rec.Error != "" {
		fmt.Fprintf(&b, "error=%s\n", rec.Error)
	}
	b.WriteString("\nTask:\n")
	b.WriteString(rec.Prompt)
	b.WriteString("\n\nTranscript:\n")
	for _, m := range rec.Transcript {
		if m.Role == "system" {
			continue
		}
		switch m.Role {
		case "assistant":
			if strings.TrimSpace(m.Content) != "" {
				fmt.Fprintf(&b, "[assistant] %s\n", strings.TrimSpace(m.Content))
			}
			for _, tc := range m.ToolCalls {
				fmt.Fprintf(&b, "[tool_call] %s(%s)\n", tc.Function.Name, tc.Function.Arguments)
			}
		case "tool":
			content := strings.TrimSpace(m.Content)
			if len(content) > 600 {
				content = filetool.UTF8SafePrefix(content, 600) + "…"
			}
			fmt.Fprintf(&b, "[tool_result:%s] %s\n", m.Name, content)
		}
	}
	return strings.TrimSpace(b.String())
}
