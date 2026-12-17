package agent

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"loop/pkg/agent/run"
	"loop/pkg/agent/tool"
	"loop/pkg/config"
	"loop/pkg/db"
	"loop/pkg/domain/evidence"
	"loop/pkg/domain/message"
	"loop/pkg/domain/model"
	transporthttp "loop/pkg/transport/http"
	"loop/pkg/ui/style"
)

const maxRetainedSubagentRuns = 40

// SubagentRunRecord records configuration, live progress, and transcript of a
// single delegated subagent execution.
type SubagentRunRecord struct {
	ID               string        `json:"id"`
	CallID           string        `json:"call_id,omitempty"`
	Name             string        `json:"name"`
	TaskKind         string        `json:"task_kind"`
	ExecutionMode    string        `json:"execution_mode"`
	Prompt           string        `json:"prompt"`
	Skills           []string      `json:"skills,omitempty"`
	Tools            []string      `json:"tools,omitempty"`
	Model            string        `json:"model,omitempty"`
	Provider         string        `json:"provider,omitempty"`
	Endpoint         string        `json:"endpoint,omitempty"`
	MaxTokens        int           `json:"max_tokens,omitempty"`
	MaxSteps         int           `json:"max_steps,omitempty"`
	Timeout          int           `json:"timeout,omitempty"`
	ReadOnly         bool          `json:"read_only,omitempty"`
	Status           string        `json:"status"` // queued, running, completed, failed, cancelled
	Step             int           `json:"step"`
	CurrentTool      string        `json:"current_tool,omitempty"`
	TokensUsed       int           `json:"tokens_used"`
	PromptTokens     int           `json:"prompt_tokens,omitempty"`
	CompletionTokens int           `json:"completion_tokens,omitempty"`
	CacheReadTokens  int           `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int           `json:"cache_write_tokens,omitempty"`
	Cost             float64       `json:"cost,omitempty"`
	StartedAt        time.Time     `json:"started_at"`
	CompletedAt      time.Time     `json:"completed_at,omitempty"`
	Duration         time.Duration `json:"duration,omitempty"`
	Output           string        `json:"output,omitempty"`
	Error            string        `json:"error,omitempty"`
	Transcript       []db.Message  `json:"transcript,omitempty"`
}

// ActiveSubagentInfo is a lightweight snapshot of a currently executing subagent.
type ActiveSubagentInfo struct {
	ID          string
	CallID      string
	Name        string
	TaskKind    string
	Status      string
	Step        int
	MaxSteps    int
	CurrentTool string
	TokensUsed  int
	MaxTokens   int
	StartedAt   time.Time
}

type subagentState struct {
	subagentMu      sync.RWMutex
	subagentSeq     atomic.Int64
	subagentRuns    []*SubagentRunRecord
	subagentActive  map[string]*ActiveSubagentInfo
	subagentSlots   chan struct{}
	subagentSlotCap int
	subagentSeqSlot chan struct{}
	subagentDepth   int
	preloadedSkills []Skill
}

type SubagentRequest struct {
	Name            string
	Prompt          string
	TaskKind        string
	ExecutionMode   string
	Skills          []string
	Tools           []string
	MaxTokens       int
	MaxSteps        int
	Timeout         int
	Model           string
	Provider        string
	Endpoint        string
	APIKey          string
	ReasoningEffort string
	SystemPrompt    string
	ReadOnly        *bool
	CallID          string
}

type resolvedSubagentSpec struct {
	Name            string
	Description     string
	SystemPrompt    string
	TaskKind        string
	ExecutionMode   string // sequential or parallel
	Skills          []string
	Tools           []string
	MaxTokens       int
	MaxSteps        int
	Timeout         int
	Model           string
	Provider        string
	Endpoint        string
	APIKey          string
	ReasoningEffort string
	ReadOnly        bool
}

func (a *Agent) SubagentsConfig() config.SubagentsConfig {
	if a == nil {
		return config.DefaultSubagentsConfig()
	}
	a.LLMProviderMu.RLock()
	defer a.LLMProviderMu.RUnlock()
	if a.Config == nil {
		return config.DefaultSubagentsConfig()
	}
	cfg := a.Config.Subagents
	cfg.Profiles = config.CopySubagentProfiles(cfg.Profiles)
	cfg.Normalize()
	return cfg
}

func (a *Agent) SubagentsAvailable() bool {
	if a == nil {
		return false
	}
	cfg := a.SubagentsConfig()
	return cfg.Enabled && cfg.MaxDepth > 0 && a.subagentDepth < cfg.MaxDepth
}

func (a *Agent) ActiveSubagents() []ActiveSubagentInfo {
	if a == nil {
		return nil
	}
	a.subagentMu.RLock()
	defer a.subagentMu.RUnlock()
	if len(a.subagentActive) == 0 {
		return nil
	}
	out := make([]ActiveSubagentInfo, 0, len(a.subagentActive))
	for _, info := range a.subagentActive {
		out = append(out, *info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].StartedAt.Before(out[j].StartedAt) })
	return out
}

func (a *Agent) SubagentRuns() []SubagentRunRecord {
	if a == nil {
		return nil
	}
	a.subagentMu.RLock()
	defer a.subagentMu.RUnlock()
	out := make([]SubagentRunRecord, 0, len(a.subagentRuns))
	for _, rec := range a.subagentRuns {
		cp := *rec
		cp.Transcript = nil // keep list snapshots lightweight
		out = append(out, cp)
	}
	return out
}

func (a *Agent) GetSubagentRun(id string) (SubagentRunRecord, bool) {
	if a == nil {
		return SubagentRunRecord{}, false
	}
	id = strings.TrimSpace(id)
	a.subagentMu.RLock()
	defer a.subagentMu.RUnlock()
	for _, rec := range a.subagentRuns {
		if strings.EqualFold(rec.ID, id) || strings.EqualFold(rec.Name, id) {
			cp := *rec
			cp.Transcript = message.CloneAll(rec.Transcript)
			return cp, true
		}
	}
	return SubagentRunRecord{}, false
}

func (a *Agent) resolveSubagentSpec(req SubagentRequest) (resolvedSubagentSpec, error) {
	subCfg := a.SubagentsConfig()
	var prof config.SubagentProfile
	hasProfile := false
	reqName := strings.TrimSpace(req.Name)
	if reqName != "" {
		if p, ok := subCfg.Profiles[reqName]; ok {
			prof = p
			hasProfile = true
		} else {
			for k, p := range subCfg.Profiles {
				if strings.EqualFold(k, reqName) || strings.EqualFold(p.Name, reqName) {
					prof = p
					hasProfile = true
					break
				}
			}
		}
	}

	endpoint := strings.TrimSpace(req.Endpoint)
	apiKey := strings.TrimSpace(req.APIKey)
	if endpoint == "" && (strings.TrimSpace(req.Provider) == "" || strings.EqualFold(strings.TrimSpace(req.Provider), prof.Provider)) {
		endpoint = strings.TrimSpace(prof.Endpoint)
		if apiKey == "" {
			apiKey = strings.TrimSpace(prof.APIKey)
		}
	}

	spec := resolvedSubagentSpec{
		Name:            tool.FirstNonEmpty(reqName, prof.Name, "worker"),
		Description:     prof.Description,
		SystemPrompt:    strings.TrimSpace(tool.FirstNonEmpty(req.SystemPrompt, prof.SystemPrompt)),
		TaskKind:        config.NormalizeSubagentTaskKind(tool.FirstNonEmpty(req.TaskKind, prof.TaskKind, "code")),
		ExecutionMode:   subCfg.ExecutionMode,
		MaxTokens:       subCfg.DefaultMaxTokens,
		MaxSteps:        subCfg.DefaultMaxSteps,
		Timeout:         subCfg.DefaultTimeout,
		Model:           strings.TrimSpace(tool.FirstNonEmpty(req.Model, prof.Model)),
		Provider:        strings.TrimSpace(tool.FirstNonEmpty(req.Provider, prof.Provider)),
		Endpoint:        endpoint,
		APIKey:          apiKey,
		ReasoningEffort: strings.TrimSpace(tool.FirstNonEmpty(req.ReasoningEffort, prof.ReasoningEffort)),
		ReadOnly:        prof.ReadOnly,
	}
	if !config.IsValidSubagentTaskKind(spec.TaskKind) {
		return resolvedSubagentSpec{}, fmt.Errorf("invalid task_kind %q (expected one of: %s)", spec.TaskKind, strings.Join(config.SubagentTaskKinds(), ", "))
	}
	if err := config.ValidateSubagentEndpoint(spec.Endpoint); err != nil {
		return resolvedSubagentSpec{}, err
	}
	if hasProfile {
		if prof.MaxTokens > 0 {
			spec.MaxTokens = prof.MaxTokens
		}
		if prof.MaxSteps > 0 {
			spec.MaxSteps = prof.MaxSteps
		}
		if prof.Timeout > 0 {
			spec.Timeout = prof.Timeout
		}
		if len(prof.Skills) > 0 {
			spec.Skills = append(spec.Skills, prof.Skills...)
		}
		if len(prof.Tools) > 0 {
			spec.Tools = append(spec.Tools, prof.Tools...)
		}
	}

	// Global mode sets the default for ad-hoc calls and "inherit" profiles.
	// Explicit profile execution_mode ("sequential" or "parallel") overrides the
	// global default because the user configured that profile directly.
	// Per-call LLM overrides may only downgrade a parallel spec to "sequential"
	// (e.g. ordered migrations) and cannot escalate a sequential spec to parallel.
	if hasProfile && (prof.ExecutionMode == "sequential" || prof.ExecutionMode == "parallel") {
		spec.ExecutionMode = prof.ExecutionMode
	} else {
		spec.ExecutionMode = subCfg.ExecutionMode
	}
	if req.ExecutionMode != "" {
		mode, err := config.NormalizeSubagentExecutionMode(req.ExecutionMode, true)
		if err != nil {
			return resolvedSubagentSpec{}, err
		}
		if spec.ExecutionMode == "parallel" && mode == "sequential" {
			spec.ExecutionMode = "sequential"
		}
	}

	if req.ReadOnly != nil {
		spec.ReadOnly = *req.ReadOnly
	}
	if config.IsReadOnlyTaskKind(spec.TaskKind) {
		spec.ReadOnly = true
	}

	// Per-call limits may tighten (or specify when default is 0) without exceeding
	// an explicit configured profile/global ceiling.
	if req.MaxTokens > 0 {
		if spec.MaxTokens > 0 {
			spec.MaxTokens = min(spec.MaxTokens, req.MaxTokens)
		} else {
			spec.MaxTokens = req.MaxTokens
		}
	}
	if req.MaxSteps > 0 {
		if spec.MaxSteps > 0 {
			spec.MaxSteps = min(spec.MaxSteps, req.MaxSteps)
		} else {
			spec.MaxSteps = req.MaxSteps
		}
	}
	if req.Timeout > 0 {
		if spec.Timeout > 0 {
			spec.Timeout = min(spec.Timeout, req.Timeout)
		} else {
			spec.Timeout = req.Timeout
		}
	}
	if len(req.Skills) > 0 {
		for _, s := range req.Skills {
			s = strings.TrimSpace(s)
			if s != "" && !slices.ContainsFunc(spec.Skills, func(cur string) bool { return strings.EqualFold(cur, s) }) {
				spec.Skills = append(spec.Skills, s)
			}
		}
	}
	if len(req.Tools) > 0 {
		spec.Tools = nil
		for _, t := range req.Tools {
			t = tool.NormalizeName(strings.TrimSpace(t))
			if t != "" && !slices.Contains(spec.Tools, t) {
				spec.Tools = append(spec.Tools, t)
			}
		}
	}

	return spec, nil
}

func (a *Agent) acquireSubagentSlot(ctx context.Context, sequential bool, maxParallel int) (func(), error) {
	var slots chan struct{}
	a.subagentMu.Lock()
	if sequential {
		if a.subagentSeqSlot == nil {
			a.subagentSeqSlot = make(chan struct{}, 1)
		}
		slots = a.subagentSeqSlot
	} else {
		if maxParallel <= 0 {
			maxParallel = 1
		}
		if a.subagentSlots == nil || a.subagentSlotCap != maxParallel {
			a.subagentSlots = make(chan struct{}, maxParallel)
			a.subagentSlotCap = maxParallel
		}
		slots = a.subagentSlots
	}
	a.subagentMu.Unlock()

	select {
	case slots <- struct{}{}:
		var once sync.Once
		return func() { once.Do(func() { <-slots }) }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (a *Agent) resolveSubagentSkills(names []string) ([]Skill, error) {
	if len(names) == 0 {
		return nil, nil
	}
	available := a.GetActiveSkills()
	if len(available) == 0 {
		if reloaded, err := a.ReloadSkillsChecked(); err == nil {
			available = reloaded
		}
	}
	resolved := make([]Skill, 0, len(names))
	for _, want := range names {
		want = strings.TrimSpace(want)
		if want == "" {
			continue
		}
		found := false
		for _, s := range available {
			if strings.EqualFold(s.Name, want) {
				resolved = append(resolved, s)
				found = true
				break
			}
		}
		if !found {
			known := make([]string, 0, len(available))
			for _, s := range available {
				if !s.DisableModelInvocation {
					known = append(known, s.Name)
				}
			}
			if len(known) > 0 {
				return nil, fmt.Errorf("skill %q not found (available: %s)", want, strings.Join(known, ", "))
			}
			return nil, fmt.Errorf("skill %q not found (no registered skills)", want)
		}
	}
	return resolved, nil
}

func (a *Agent) resolveChildAllowlist(spec resolvedSubagentSpec, canNest bool) []string {
	var base []string
	if len(spec.Tools) > 0 {
		base = append([]string(nil), spec.Tools...)
	} else if kindTools := config.ToolsForTaskKind(spec.TaskKind, spec.ReadOnly); len(kindTools) > 0 {
		base = kindTools
	} else if a.Registry != nil {
		for name := range a.Registry.GetAllExecutors() {
			base = append(base, name)
		}
	}
	readOnlyAllowed := map[string]bool{
		"read": true, "grep": true, "find_files": true, "list_directory": true, "load_skill": true, "inspect_subagent": true,
	}
	filtered := make([]string, 0, len(base)+2)
	seen := make(map[string]bool)
	add := func(name string) {
		norm := tool.NormalizeName(name)
		if norm == "" || seen[norm] {
			return
		}
		if norm == "ask_user" || norm == "todo" {
			return
		}
		if (norm == "subagent" || norm == "inspect_subagent") && !canNest {
			return
		}
		if spec.ReadOnly && !readOnlyAllowed[norm] {
			return
		}
		if a.Registry != nil {
			if _, ok := a.Registry.Lookup(norm); !ok || a.Registry.IsDisabled(norm) {
				return
			}
		}
		seen[norm] = true
		filtered = append(filtered, norm)
	}
	for _, name := range base {
		add(name)
	}
	if canNest && !seen["subagent"] {
		add("subagent")
		add("inspect_subagent")
	}
	sort.Strings(filtered)
	return filtered
}

func formatSubagentLiveStatus(info *ActiveSubagentInfo) string {
	if info == nil {
		return "  running subagent…"
	}
	elapsed := time.Since(info.StartedAt).Round(100 * time.Millisecond)
	var parts []string
	if info.Status == "queued" {
		parts = append(parts, "queued (waiting for slot)")
	} else {
		if info.MaxSteps > 0 {
			parts = append(parts, fmt.Sprintf("step %d/%d", max(1, info.Step), info.MaxSteps))
		} else if info.Step > 0 {
			parts = append(parts, fmt.Sprintf("step %d", info.Step))
		} else {
			parts = append(parts, "starting")
		}
		if info.CurrentTool != "" {
			parts = append(parts, info.CurrentTool)
		}
	}
	if info.MaxTokens > 0 {
		parts = append(parts, fmt.Sprintf("~%s/%s tok", formatCompactSubagentTokens(info.TokensUsed), formatCompactSubagentTokens(info.MaxTokens)))
	} else if info.TokensUsed > 0 {
		parts = append(parts, fmt.Sprintf("~%s tok", formatCompactSubagentTokens(info.TokensUsed)))
	}
	if elapsed > 0 {
		parts = append(parts, style.FormatElapsedDuration(elapsed, false))
	}
	return "  ↳ " + strings.Join(parts, " · ")
}

func formatCompactSubagentTokens(n int) string {
	if n >= 1000 {
		return fmt.Sprintf("%.1fk", float64(n)/1000.0)
	}
	return fmt.Sprintf("%d", n)
}

func composeSubagentInstruction(spec resolvedSubagentSpec) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are Loop subagent %q (task kind: %s).", spec.Name, spec.TaskKind)
	if spec.SystemPrompt != "" {
		b.WriteString("\n")
		b.WriteString(spec.SystemPrompt)
	}
	if spec.ReadOnly {
		b.WriteString("\nRead-only scope: inspect files and report concrete findings with exact paths and line numbers; do not attempt mutations.")
	}
	b.WriteString("\nComplete only the delegated objective concisely and return a clear final report of findings, edits, and verification.")
	return b.String()
}

const subagentSyntheticProviderKey = "_subagent_endpoint"

// applySubagentEndpointConfig configures childCfg to connect to the subagent's
// chosen saved /provider, direct custom endpoint URL, or both, while ensuring
// parent credentials and non-OpenAI provider protocols never leak to a distinct
// custom endpoint.
func applySubagentEndpointConfig(childCfg *config.Config, spec resolvedSubagentSpec) (string, error) {
	if childCfg == nil {
		return "", fmt.Errorf("child configuration is nil")
	}
	if spec.Endpoint != "" {
		if err := config.ValidateSubagentEndpoint(spec.Endpoint); err != nil {
			return "", err
		}
	}
	if spec.Provider != "" {
		if err := childCfg.ActivateProvider(spec.Provider); err != nil {
			return "", err
		}
		if spec.Endpoint == "" && spec.APIKey == "" {
			return spec.Provider, nil
		}
		prof := childCfg.Providers[spec.Provider]
		if spec.Endpoint != "" {
			prof.Endpoint = spec.Endpoint
			childCfg.Endpoint = spec.Endpoint
		}
		if spec.APIKey != "" {
			prof.APIKey = spec.APIKey
			childCfg.APIKey = spec.APIKey
		}
		if childCfg.Providers == nil {
			childCfg.Providers = make(map[string]config.ProviderConfig)
		}
		childCfg.Providers[subagentSyntheticProviderKey] = prof
		childCfg.ActiveProvider = subagentSyntheticProviderKey
		return spec.Provider, nil
	}
	if spec.Endpoint != "" {
		// Detach from parent's active provider so parent secrets, headers, and
		// provider-specific protocols never leak to a standalone custom endpoint.
		childCfg.ActiveProvider = ""
		childCfg.Endpoint = spec.Endpoint
		childCfg.APIKey = spec.APIKey
		childCfg.ChatCapabilities = config.ChatCapabilities{}
		return "", nil
	}
	return childCfg.ActiveProvider, nil
}

func subagentEndpointHost(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Host
}

// RunSubagent executes a bounded child agent using the shared RunAgentLoop
// engine, respecting execution mode, max_parallel slots, token/step/time caps,
// task kind tool allowlists, and preloaded skills.
func (a *Agent) RunSubagent(ctx context.Context, req SubagentRequest) (*SubagentRunRecord, error) {
	if a == nil {
		return nil, fmt.Errorf("agent is unavailable")
	}
	if strings.TrimSpace(req.Prompt) == "" {
		return nil, fmt.Errorf("subagent task prompt cannot be empty")
	}
	subCfg := a.SubagentsConfig()
	if !subCfg.Enabled || subCfg.MaxDepth <= 0 {
		return nil, fmt.Errorf("subagents are disabled (enable in /agent or set subagents.enabled=true and subagents.max_depth>=1)")
	}
	if a.subagentDepth >= subCfg.MaxDepth {
		return nil, fmt.Errorf("maximum subagent nesting depth (%d) reached", subCfg.MaxDepth)
	}

	spec, err := a.resolveSubagentSpec(req)
	if err != nil {
		return nil, err
	}
	preloadedSkills, err := a.resolveSubagentSkills(spec.Skills)
	if err != nil {
		return nil, err
	}

	canNest := a.subagentDepth+1 < subCfg.MaxDepth
	allowlist := a.resolveChildAllowlist(spec, canNest)
	if len(allowlist) == 0 {
		return nil, fmt.Errorf("subagent %q has no available tools for task_kind %q", spec.Name, spec.TaskKind)
	}

	runID := fmt.Sprintf("sub-%d", a.subagentSeq.Add(1))
	startedAt := time.Now()
	rec := &SubagentRunRecord{
		ID:            runID,
		CallID:        req.CallID,
		Name:          spec.Name,
		TaskKind:      spec.TaskKind,
		ExecutionMode: spec.ExecutionMode,
		Prompt:        req.Prompt,
		Skills:        slices.Clone(spec.Skills),
		Tools:         slices.Clone(allowlist),
		Model:         spec.Model,
		MaxTokens:     spec.MaxTokens,
		MaxSteps:      spec.MaxSteps,
		Timeout:       spec.Timeout,
		ReadOnly:      spec.ReadOnly,
		Status:        "queued",
		StartedAt:     startedAt,
	}

	activeInfo := &ActiveSubagentInfo{
		ID:        runID,
		CallID:    req.CallID,
		Name:      spec.Name,
		TaskKind:  spec.TaskKind,
		Status:    "queued",
		MaxSteps:  spec.MaxSteps,
		MaxTokens: spec.MaxTokens,
		StartedAt: startedAt,
	}

	publishStatus := func() {
		if req.CallID == "" {
			return
		}
		a.subagentMu.RLock()
		snap := *activeInfo
		a.subagentMu.RUnlock()
		a.SetLiveToolStatus(req.CallID, formatSubagentLiveStatus(&snap))
	}

	a.subagentMu.Lock()
	if a.subagentActive == nil {
		a.subagentActive = make(map[string]*ActiveSubagentInfo)
	}
	a.subagentActive[runID] = activeInfo
	a.subagentRuns = append(a.subagentRuns, rec)
	if len(a.subagentRuns) > maxRetainedSubagentRuns {
		a.subagentRuns = a.subagentRuns[len(a.subagentRuns)-maxRetainedSubagentRuns:]
	}
	a.subagentMu.Unlock()
	a.exposeDiscoveredTools(ctx, "inspect_subagent")
	publishStatus()

	defer func() {
		a.subagentMu.Lock()
		delete(a.subagentActive, runID)
		a.subagentMu.Unlock()
		if req.CallID != "" {
			a.ClearLiveToolStatus(req.CallID)
		}
	}()

	releaseSlot, err := a.acquireSubagentSlot(ctx, spec.ExecutionMode != "parallel", max(1, subCfg.MaxParallel))
	if err != nil {
		a.finishSubagentRecord(rec, "cancelled", "", err, nil)
		return rec, err
	}
	defer releaseSlot()

	parentCfg, err := a.Configuration()
	if err != nil {
		a.finishSubagentRecord(rec, "failed", "", err, nil)
		return rec, err
	}
	childCfg, err := config.Clone(parentCfg)
	if err != nil {
		a.finishSubagentRecord(rec, "failed", "", err, nil)
		return rec, err
	}
	appliedProvider, err := applySubagentEndpointConfig(childCfg, spec)
	if err != nil {
		a.finishSubagentRecord(rec, "failed", "", err, nil)
		return rec, err
	}
	if spec.Model != "" {
		childCfg.Model = spec.Model
	}
	if spec.ReasoningEffort != "" {
		effort, err := config.ParseReasoningEffort(spec.ReasoningEffort)
		if err != nil {
			a.finishSubagentRecord(rec, "failed", "", err, nil)
			return rec, err
		}
		childCfg.ReasoningEffort = effort
	}
	childCfg.MaxReasoningSteps = max(1, spec.MaxSteps)
	childCfg.GuidedMode = false
	childCfg.Nostop = config.NostopConfig{}
	childCfg.ToolExposure = "full"
	childCfg.AutoApprove = true
	childCfg.AskUserMode = "disabled"
	childCfg.SystemInstruction = composeSubagentInstruction(spec)

	child := NewAgentAt(childCfg, a.ConfigPath, a.HTTPClient, a.WorkspaceRoot)
	defer func() {
		child.KillAllTasks()
		if child.CancelLifetime != nil {
			child.CancelLifetime()
		}
	}()
	child.subagentDepth = a.subagentDepth + 1
	child.Credentials = a.Credentials
	child.DebugLogger = a.DebugLogger
	child.FileObservations = a.FileObservations
	child.Ephemeral = true
	child.SetActiveSkills(a.GetActiveSkills())
	child.preloadedSkills = preloadedSkills

	// Preserve non-HTTP/mock providers from parent for deterministic tests, and
	// reuse already-probed HTTP server capabilities (context window, reasoning,
	// token counter) when targeting the same endpoint/model so parallel fan-out
	// avoids redundant /props and /v1/models probes.
	a.LLMProviderMu.RLock()
	parentProvider := a.LLMProvider
	a.LLMProviderMu.RUnlock()
	if parentProvider != nil {
		if parentHTTP, isHTTP := parentProvider.(*OpenAICompatibleProvider); !isHTTP {
			child.LLMProvider = parentProvider
		} else {
			child.LLMProvider = child.compatibleProvider(childCfg, parentHTTP)
		}
	}

	childCtx := ctx
	if spec.Timeout > 0 {
		var cancel context.CancelFunc
		childCtx, cancel = context.WithTimeout(childCtx, time.Duration(spec.Timeout)*time.Second)
		defer cancel()
	}
	if spec.MaxTokens > 0 {
		childCtx = run.WithTotalTokenBudget(childCtx, spec.MaxTokens)
	}

	a.subagentMu.Lock()
	activeInfo.Status = "running"
	activeInfo.Step = 1
	rec.Status = "running"
	rec.Model = childCfg.Model
	rec.Provider = appliedProvider
	rec.Endpoint = transporthttp.RedactURL(childCfg.Endpoint)
	a.subagentMu.Unlock()
	publishStatus()

	var trackedTokens atomic.Int64
	child.EventSink = func(ev Event) error {
		changed := false
		a.subagentMu.Lock()
		switch ev.Type {
		case "turn_start":
			if data, ok := ev.Data.(map[string]int); ok && data["step"] > 0 {
				activeInfo.Step = data["step"]
				rec.Step = data["step"]
				changed = true
			}
		case "tool_execution_start":
			if ev.ToolCall != nil {
				activeInfo.CurrentTool = ev.ToolCall.Function.Name
				changed = true
			}
		case "tool_execution_end":
			activeInfo.CurrentTool = ""
			changed = true
		case "message_end":
			if ev.Message != nil && ev.Message.Role == "assistant" {
				rec.PromptTokens += ev.Message.PromptTokens
				rec.CompletionTokens += ev.Message.CompletionTokens
				rec.CacheReadTokens += ev.Message.CacheReadTokens
				rec.CacheWriteTokens += ev.Message.CacheWriteTokens
				if ev.Message.Cost != nil {
					rec.Cost += *ev.Message.Cost
				} else if ev.Message.Usage != nil && ev.Message.Usage.Cost != nil {
					rec.Cost += *ev.Message.Usage.Cost
				}
				stepTokens := ev.Message.PromptTokens + ev.Message.CompletionTokens
				if stepTokens == 0 {
					stepTokens = EstimateMessageTokens(*ev.Message)
				}
				if stepTokens > 0 {
					trackedTokens.Add(int64(stepTokens))
				}
				used, _ := run.TotalTokenBudgetUsage(childCtx)
				if int(trackedTokens.Load()) > used {
					used = int(trackedTokens.Load())
				}
				activeInfo.TokensUsed = used
				rec.TokensUsed = used
				changed = true
			}
		}
		a.subagentMu.Unlock()
		if changed {
			publishStatus()
		}
		return nil
	}

	// Keep live elapsed time ticking while waiting on slow LLM/tool calls.
	stopTicker := make(chan struct{})
	tickerDone := make(chan struct{})
	go func() {
		defer close(tickerDone)
		t := time.NewTicker(500 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-stopTicker:
				return
			case <-t.C:
				used, _ := run.TotalTokenBudgetUsage(childCtx)
				if used > 0 {
					a.subagentMu.Lock()
					if used > activeInfo.TokensUsed {
						activeInfo.TokensUsed = used
						rec.TokensUsed = used
					}
					a.subagentMu.Unlock()
				}
				publishStatus()
			}
		}
	}()

	var childMsgs []db.Message
	result, runErr := child.RunAgentLoop(childCtx, io.Discard, &childMsgs, req.Prompt, allowlist, style.GetTheme("plain"), true, "")
	close(stopTicker)
	<-tickerDone

	used, _ := run.TotalTokenBudgetUsage(childCtx)
	if int(trackedTokens.Load()) > used {
		used = int(trackedTokens.Load())
	}
	a.subagentMu.Lock()
	if result.Turns > rec.Step {
		rec.Step = result.Turns
	}
	if used > rec.TokensUsed {
		rec.TokensUsed = used
	}
	a.subagentMu.Unlock()

	finalOutput := extractSubagentFinalOutput(childMsgs)
	status := "completed"
	if runErr != nil {
		if ctx.Err() != nil {
			status = "cancelled"
		} else {
			status = "failed"
		}
	}
	a.finishSubagentRecord(rec, status, finalOutput, runErr, childMsgs)
	if runErr != nil {
		if finalOutput != "" {
			return rec, fmt.Errorf("subagent %s (%s) stopped (%v): %s", rec.ID, rec.Name, runErr, finalOutput)
		}
		return rec, fmt.Errorf("subagent %s (%s) failed: %w", rec.ID, rec.Name, runErr)
	}
	return rec, nil
}

func (a *Agent) finishSubagentRecord(rec *SubagentRunRecord, status, output string, err error, transcript []db.Message) {
	a.subagentMu.Lock()
	defer a.subagentMu.Unlock()
	rec.Status = status
	rec.Output = output
	rec.CompletedAt = time.Now()
	rec.Duration = rec.CompletedAt.Sub(rec.StartedAt)
	if err != nil {
		rec.Error = err.Error()
	}
	if len(transcript) > 0 {
		rec.Transcript = message.CloneAll(transcript)
	}
}

func extractSubagentFinalOutput(messages []db.Message) string {
	for i := len(messages) - 1; i >= 0; i-- {
		m := messages[i]
		if m.Role == "assistant" && strings.TrimSpace(m.Content) != "" {
			return strings.TrimSpace(m.Content)
		}
	}
	return "(subagent finished with no final text output)"
}

// FormatSubagentResult formats a completed subagent record for return to the parent model.
func FormatSubagentResult(rec *SubagentRunRecord) string {
	if rec == nil {
		return ""
	}
	var meta []string
	meta = append(meta, rec.ID, rec.Name, rec.TaskKind, rec.Status)
	if rec.Step > 0 {
		meta = append(meta, fmt.Sprintf("%d steps", rec.Step))
	}
	if rec.MaxTokens > 0 {
		meta = append(meta, fmt.Sprintf("~%s/%s tok", formatCompactSubagentTokens(rec.TokensUsed), formatCompactSubagentTokens(rec.MaxTokens)))
	} else if rec.TokensUsed > 0 {
		meta = append(meta, fmt.Sprintf("~%s tok", formatCompactSubagentTokens(rec.TokensUsed)))
	}
	if rec.Duration > 0 {
		meta = append(meta, style.FormatElapsedDuration(rec.Duration, false))
	}
	header := "[" + strings.Join(meta, " · ") + "]"
	if rec.Output == "" {
		return header
	}
	return header + "\n" + rec.Output
}

func (a *Agent) subagentEvidence(rec *SubagentRunRecord, err error) *evidence.Record {
	outcome := evidence.Succeeded
	if err != nil {
		outcome = evidence.Failed
	}
	target := "subagent"
	if rec != nil {
		target = rec.Name
	}
	return &evidence.Record{
		Kind:    "subagent",
		Target:  target,
		Outcome: outcome,
	}
}

func (a *Agent) preloadedSkillList() []Skill {
	if a == nil {
		return nil
	}
	a.subagentMu.RLock()
	defer a.subagentMu.RUnlock()
	return slices.Clone(a.preloadedSkills)
}

func (a *Agent) subagentPromptSummary() string {
	if a == nil || !a.SubagentsAvailable() {
		return ""
	}
	cfg := a.SubagentsConfig()
	modeHint := "sequential (Ansible turn-by-turn: subagents run strictly one by one in order)"
	if cfg.ExecutionMode == "parallel" {
		modeHint = fmt.Sprintf("parallel (up to %d concurrent subagents when called together in one turn)", max(1, cfg.MaxParallel))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Orchestration mode: %s.", modeHint)
	if cfg.DefaultMaxTokens > 0 {
		fmt.Fprintf(&b, " Default token cap: %d.", cfg.DefaultMaxTokens)
	}
	if len(cfg.Profiles) > 0 {
		names := slices.Sorted(maps.Keys(cfg.Profiles))
		b.WriteString("\nConfigured profiles:")
		for _, name := range names {
			p := cfg.Profiles[name]
			var tags []string
			tags = append(tags, tool.FirstNonEmpty(p.TaskKind, "code"))
			if p.ExecutionMode != "" && p.ExecutionMode != "inherit" {
				tags = append(tags, p.ExecutionMode)
			}
			if p.Provider != "" {
				tags = append(tags, "@"+p.Provider)
			} else if host := subagentEndpointHost(p.Endpoint); host != "" {
				tags = append(tags, "@"+host)
			}
			if p.MaxTokens > 0 {
				tags = append(tags, fmt.Sprintf("%dtok", p.MaxTokens))
			}
			if len(p.Skills) > 0 {
				tags = append(tags, "skills:"+strings.Join(p.Skills, ","))
			}
			desc := strings.TrimSpace(p.Description)
			if desc != "" {
				fmt.Fprintf(&b, "\n- %s [%s]: %s", name, strings.Join(tags, " · "), desc)
			} else {
				fmt.Fprintf(&b, "\n- %s [%s]", name, strings.Join(tags, " · "))
			}
		}
	}
	return b.String()
}

// PricingForModel returns the configured USD-per-1M pricing for a model ID.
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

// CalculateSessionCost sums total USD cost across main conversation messages
// and subagent runs, using persisted message costs when present and falling
// back to live configured model prices so retroactive price edits apply immediately.
func (a *Agent) CalculateSessionCost(messages []db.Message) (cost float64, known bool) {
	if a == nil {
		return 0, false
	}
	a.LLMProviderMu.RLock()
	cfg := a.Config
	a.LLMProviderMu.RUnlock()
	defaultModel := ""
	defaultProvider := ""
	if cfg != nil {
		defaultModel = cfg.Model
		defaultProvider = cfg.ActiveProvider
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
		known = true
	}

	runningContextEst := 0
	for _, m := range messages {
		msgEst := EstimateMessageTokens(m)
		if m.Usage != nil && m.Usage.Cost != nil && (m.Usage.Input+m.Usage.Output+m.Usage.CacheRead+m.Usage.CacheWrite > 0 || *m.Usage.Cost > 0) {
			cost += *m.Usage.Cost
			known = true
			runningContextEst += msgEst
			continue
		}
		if m.Cost != nil && (m.PromptTokens+m.CompletionTokens+m.CacheReadTokens+m.CacheWriteTokens > 0 || *m.Cost > 0) {
			cost += *m.Cost
			known = true
			runningContextEst += msgEst
			continue
		}
		inTok, outTok, crTok, cwTok := m.PromptTokens, m.CompletionTokens, m.CacheReadTokens, m.CacheWriteTokens
		if m.Usage != nil {
			inTok, outTok, crTok, cwTok = m.Usage.Input, m.Usage.Output, m.Usage.CacheRead, m.Usage.CacheWrite
		}
		if inTok+outTok+crTok+cwTok == 0 {
			if m.Role == "assistant" {
				inTok = runningContextEst
				outTok = msgEst
			} else {
				runningContextEst += msgEst
				continue
			}
		}
		modelID := m.Model
		if modelID == "" && m.Role == "assistant" {
			modelID = m.Name
		}
		if p := lookup(m.Provider, modelID); p != nil {
			if c := p.Cost(inTok, outTok, crTok, cwTok); c != nil {
				cost += *c
				known = true
			}
		}
		runningContextEst += msgEst
	}

	for _, r := range a.SubagentRuns() {
		if r.Cost > 0 {
			cost += r.Cost
			known = true
			continue
		}
		if r.PromptTokens+r.CompletionTokens > 0 {
			if p := lookup(r.Provider, r.Model); p != nil {
				if c := p.Cost(r.PromptTokens, r.CompletionTokens, r.CacheReadTokens, r.CacheWriteTokens); c != nil {
					cost += *c
					known = true
				}
			}
		}
	}
	return cost, known
}
