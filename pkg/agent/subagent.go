package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gni/loop/pkg/agent/run"
	"github.com/gni/loop/pkg/agent/tool"
	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/domain/evidence"
	"github.com/gni/loop/pkg/domain/message"
	domaintool "github.com/gni/loop/pkg/domain/tool"
	transporthttp "github.com/gni/loop/pkg/transport/http"
	"github.com/gni/loop/pkg/ui/style"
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
	ToolCalls        int           `json:"tool_calls,omitempty"`
	ToolErrors       int           `json:"tool_errors,omitempty"`
	TokensUsed       int           `json:"tokens_used"`
	PromptTokens     int           `json:"prompt_tokens,omitempty"`
	CompletionTokens int           `json:"completion_tokens,omitempty"`
	CacheReadTokens  int           `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int           `json:"cache_write_tokens,omitempty"`
	Cost             float64       `json:"cost,omitempty"`
	Estimated        bool          `json:"estimated,omitempty"`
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
	ToolCalls   int
	ToolErrors  int
	TokensUsed  int
	MaxTokens   int
	StartedAt   time.Time
}

type subagentState struct {
	subagentMu             sync.RWMutex
	subagentSeq            atomic.Int64
	subagentRuns           []*SubagentRunRecord
	subagentActive         map[string]*ActiveSubagentInfo
	subagentLiveTranscript map[string]func() []db.Message
	subagentSeqActive      bool
	subagentParallelActive int
	subagentNotify         chan struct{}
	subagentDepth          int
	preloadedSkills        []tool.Skill
	subagentStream         StreamRenderer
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

func (a *Agent) ClearSubagentRuns() {
	if a == nil {
		return
	}
	a.subagentMu.Lock()
	a.subagentRuns = nil
	a.subagentMu.Unlock()
}

func (a *Agent) CountActiveSubagents() int {
	if a == nil {
		return 0
	}
	a.subagentMu.RLock()
	defer a.subagentMu.RUnlock()
	return len(a.subagentActive)
}

func (a *Agent) CountSubagentRuns() int {
	if a == nil {
		return 0
	}
	a.subagentMu.RLock()
	defer a.subagentMu.RUnlock()
	return len(a.subagentRuns)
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
	var (
		found  bool
		cp     SubagentRunRecord
		liveFn func() []db.Message
	)
	for _, rec := range a.subagentRuns {
		if strings.EqualFold(rec.ID, id) || strings.EqualFold(rec.Name, id) {
			cp = *rec
			cp.Transcript = message.CloneAll(rec.Transcript)
			if len(cp.Transcript) == 0 && a.subagentLiveTranscript != nil {
				liveFn = a.subagentLiveTranscript[rec.ID]
			}
			found = true
			break
		}
	}
	a.subagentMu.RUnlock()
	if !found {
		return SubagentRunRecord{}, false
	}
	if liveFn != nil {
		cp.Transcript = liveFn()
	}
	return cp, true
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

	// Per-call max_tokens overrides the global default (so the parent can raise
	// the budget for larger audits), while an explicit profile cap stays enforced.
	if req.MaxTokens > 0 {
		if hasProfile && prof.MaxTokens > 0 {
			spec.MaxTokens = min(prof.MaxTokens, req.MaxTokens)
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
			t = domaintool.NormalizeName(strings.TrimSpace(t))
			if t != "" && !slices.Contains(spec.Tools, t) {
				spec.Tools = append(spec.Tools, t)
			}
		}
	}

	return spec, nil
}

func (a *Agent) acquireSubagentSlot(ctx context.Context, sequential bool, maxParallel int) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !sequential && maxParallel <= 0 {
		maxParallel = 1
	}

	a.subagentMu.Lock()
	for {
		if sequential {
			if !a.subagentSeqActive {
				a.subagentSeqActive = true
				break
			}
		} else if a.subagentParallelActive < maxParallel {
			a.subagentParallelActive++
			break
		}
		if a.subagentNotify == nil {
			a.subagentNotify = make(chan struct{})
		}
		wait := a.subagentNotify
		a.subagentMu.Unlock()

		select {
		case <-wait:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		a.subagentMu.Lock()
	}
	a.subagentMu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			a.subagentMu.Lock()
			if sequential {
				a.subagentSeqActive = false
			} else if a.subagentParallelActive > 0 {
				a.subagentParallelActive--
			}
			if a.subagentNotify != nil {
				close(a.subagentNotify)
				a.subagentNotify = nil
			}
			a.subagentMu.Unlock()
		})
	}, nil
}

func (a *Agent) resolveSubagentSkills(names []string) ([]tool.Skill, error) {
	if len(names) == 0 {
		return nil, nil
	}
	available := a.GetActiveSkills()
	if len(available) == 0 {
		reloaded, err := a.ReloadSkillsChecked()
		if err != nil {
			return nil, fmt.Errorf("reload skills while resolving %s: %w", strings.Join(names, ", "), err)
		}
		available = reloaded
	}
	resolved := make([]tool.Skill, 0, len(names))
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
		base = slices.Clone(spec.Tools)
	} else if kindTools := config.ToolsForTaskKind(spec.TaskKind, spec.ReadOnly); len(kindTools) > 0 {
		base = kindTools
	} else if a.Registry != nil {
		for name := range a.Registry.GetAllExecutors() {
			base = append(base, name)
		}
	}
	explicitLoadSkill := false
	for _, name := range spec.Tools {
		if domaintool.NormalizeName(name) == "load_skill" {
			explicitLoadSkill = true
			break
		}
	}
	filtered := make([]string, 0, len(base)+2)
	seen := make(map[string]bool)
	add := func(name string) {
		norm := domaintool.NormalizeName(name)
		if norm == "" || seen[norm] {
			return
		}
		if norm == "ask_user" || norm == "todo" {
			return
		}
		// Skip the skill loader (and its catalog prompt bloat) unless the
		// caller explicitly requested load_skill for this subagent.
		if norm == "load_skill" && !explicitLoadSkill {
			return
		}
		if (norm == "subagent" || norm == "inspect_subagent") && !canNest {
			return
		}
		if spec.ReadOnly && !tool.IsWorkspaceReadOnly(norm) {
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
	slices.Sort(filtered)
	return filtered
}

const (
	subagentLiveMaxLines     = 14
	subagentLiveMaxLineCells = 120
	subagentLiveMaxPartial   = 512
)

// subagentLiveBuffer retains a bounded rolling tail of sanitized output lines
// from a running subagent so uncollapsed UI views can stream progress safely
// without interleaving parallel runs.
type subagentLiveBuffer struct {
	mu      sync.Mutex
	lines   []string
	partial string
}

func (b *subagentLiveBuffer) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	clean := sanitizeSubagentStreamText(string(p))
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, r := range clean {
		if r == '\n' {
			b.flushPartialLocked(false)
			continue
		}
		b.partial += string(r)
		if len(b.partial) >= subagentLiveMaxPartial {
			b.flushPartialLocked(false)
		}
	}
	return len(p), nil
}

func (b *subagentLiveBuffer) ensureBoundary() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if strings.TrimSpace(b.partial) != "" {
		b.flushPartialLocked(false)
	}
}

func (b *subagentLiveBuffer) appendLine(line string) {
	clean := strings.TrimSpace(sanitizeSubagentStreamText(line))
	if clean == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if strings.TrimSpace(b.partial) != "" {
		b.flushPartialLocked(false)
	}
	b.pushLineLocked(clean)
}

func (b *subagentLiveBuffer) flushPartialLocked(keepEmpty bool) {
	trimmed := strings.TrimSpace(b.partial)
	b.partial = ""
	if trimmed == "" && !keepEmpty {
		return
	}
	b.pushLineLocked(trimmed)
}

func (b *subagentLiveBuffer) pushLineLocked(line string) {
	if line == "" {
		return
	}
	b.lines = append(b.lines, style.TruncateCells(line, subagentLiveMaxLineCells))
	if len(b.lines) > subagentLiveMaxLines {
		b.lines = slices.Clone(b.lines[len(b.lines)-subagentLiveMaxLines:])
	}
}

func (b *subagentLiveBuffer) tailLines() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]string, 0, len(b.lines)+1)
	out = append(out, b.lines...)
	if cur := strings.TrimSpace(b.partial); cur != "" {
		out = append(out, style.TruncateCells(cur, subagentLiveMaxLineCells))
	}
	if len(out) > subagentLiveMaxLines {
		out = out[len(out)-subagentLiveMaxLines:]
	}
	return out
}

func sanitizeSubagentStreamText(s string) string {
	return style.SanitizeStreamText(s)
}

type subagentStreamRenderer struct {
	mu           sync.Mutex
	buf          *subagentLiveBuffer
	showThinking bool
	inReasoning  bool
	inText       bool
	onPhase      func(string)
}

func (s *subagentStreamRenderer) Write(content string) {
	if content == "" {
		return
	}
	s.mu.Lock()
	wasText := s.inText
	if !s.inText {
		if s.inReasoning {
			s.buf.ensureBoundary()
		}
		s.inReasoning = false
		s.inText = true
	}
	s.mu.Unlock()
	if !wasText && s.onPhase != nil {
		s.onPhase("writing")
	}
	_, _ = s.buf.Write([]byte(content))
}

func (s *subagentStreamRenderer) WriteReasoning(content string) {
	if content == "" {
		return
	}
	s.mu.Lock()
	first := !s.inReasoning
	if first {
		s.inReasoning = true
		s.inText = false
	}
	show := s.showThinking
	s.mu.Unlock()
	if first {
		if s.onPhase != nil {
			s.onPhase("thinking")
		}
		if show {
			s.buf.ensureBoundary()
			_, _ = s.buf.Write([]byte("⋯ "))
		}
	}
	if show {
		_, _ = s.buf.Write([]byte(content))
	}
}

func (s *subagentStreamRenderer) Flush() {}
func (s *subagentStreamRenderer) HasOutput() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inText || s.inReasoning
}
func (s *subagentStreamRenderer) StartToolCall(name string, _ int) {
	norm := domaintool.NormalizeName(name)
	s.mu.Lock()
	s.inReasoning = false
	s.inText = false
	s.mu.Unlock()
	if norm != "" && s.onPhase != nil {
		s.onPhase("drafting " + norm)
	}
}
func (s *subagentStreamRenderer) WriteToolCall(string)                       {}
func (s *subagentStreamRenderer) GetToolTitleLineNumber(int) int             { return -1 }
func (s *subagentStreamRenderer) DidStreamToolBody(int) bool                 { return false }
func (s *subagentStreamRenderer) CompleteToolCall(int, string, string, bool) {}
func (s *subagentStreamRenderer) GetReasoningDuration() float64              { return 0 }

func (s *subagentStreamRenderer) resetTurn() {
	s.mu.Lock()
	s.inReasoning = false
	s.inText = false
	s.mu.Unlock()
}

func compactSubagentToolTarget(rawArgs string) string {
	rawArgs = strings.TrimSpace(rawArgs)
	if rawArgs == "" || rawArgs == "{}" {
		return ""
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(rawArgs), &m); err != nil {
		return ""
	}
	for _, key := range []string{"path", "file_path", "filename", "command", "cmd", "pattern", "query", "url", "name"} {
		if v, ok := m[key].(string); ok {
			if s := strings.Join(strings.Fields(v), " "); s != "" {
				return style.TruncateCells(s, 72)
			}
		}
	}
	return ""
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
	b.WriteString("\nBatch independent read/grep/find_files calls in one turn to minimize steps and token usage.")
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

func (a *Agent) prepareSubagentChild(spec resolvedSubagentSpec, preloadedSkills []tool.Skill, streamRenderer *subagentStreamRenderer) (*Agent, *config.Config, string, error) {
	parentCfg, err := a.Configuration()
	if err != nil {
		return nil, nil, "", err
	}
	childCfg, err := config.Clone(parentCfg)
	if err != nil {
		return nil, nil, "", err
	}
	appliedProvider, err := applySubagentEndpointConfig(childCfg, spec)
	if err != nil {
		return nil, nil, "", err
	}
	if spec.Model != "" {
		childCfg.Model = spec.Model
	}
	if spec.ReasoningEffort != "" {
		effort, err := config.ParseReasoningEffort(spec.ReasoningEffort)
		if err != nil {
			return nil, nil, "", err
		}
		childCfg.ReasoningEffort = effort
	}
	childCfg.MaxReasoningSteps = max(1, spec.MaxSteps)
	childCfg.GuidedMode = false
	childCfg.Nostop = config.NostopConfig{}
	childCfg.ToolExposure = "full"
	childCfg.AutoApprove = true
	childCfg.AskUserMode = "disabled"
	childCfg.DebugLogFile = "off"
	childCfg.SystemInstruction = composeSubagentInstruction(spec)

	child := NewAgentAt(childCfg, a.ConfigPath, a.HTTPClient, a.WorkspaceRoot)
	child.subagentStream = streamRenderer
	child.subagentDepth = a.subagentDepth + 1
	child.Credentials = a.Credentials
	child.DebugLogger = a.debugLogger()
	child.FileObservations = a.FileObservations
	child.TurnBackups = a.TurnBackups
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
	return child, childCfg, appliedProvider, nil
}

type subagentRunTracker struct {
	agent          *Agent
	rec            *SubagentRunRecord
	active         *ActiveSubagentInfo
	liveBuf        subagentLiveBuffer
	streamRenderer *subagentStreamRenderer
	callID         string
	trackedTokens  atomic.Int64
	activeTools    map[string]string
	activeOrder    []string
	emptyIDSeq     int
	emptyIDQueues  map[string][]string
}

func (t *subagentRunTracker) publishStatus() {
	if t.callID == "" {
		return
	}
	t.agent.subagentMu.RLock()
	snap := *t.active
	t.agent.subagentMu.RUnlock()
	status := formatSubagentLiveStatus(&snap)
	if tail := t.liveBuf.tailLines(); len(tail) > 0 {
		status += "\n" + strings.Join(tail, "\n")
	}
	t.agent.SetLiveToolStatus(t.callID, status)
}

func (t *subagentRunTracker) setPhase(phase string) {
	t.agent.subagentMu.Lock()
	changed := false
	cur := t.active.CurrentTool
	if cur == "" || strings.HasPrefix(cur, "drafting ") || cur == "thinking" || cur == "writing" || cur == "waiting" {
		if cur != phase {
			t.active.CurrentTool = phase
			changed = true
		}
	}
	t.agent.subagentMu.Unlock()
	if changed {
		t.publishStatus()
	}
}

func (t *subagentRunTracker) syncToolLabelLocked() {
	if len(t.activeOrder) == 0 {
		t.active.CurrentTool = ""
		return
	}
	t.active.CurrentTool = t.activeTools[t.activeOrder[len(t.activeOrder)-1]]
}

func (t *subagentRunTracker) handleEvent(childCtx context.Context, ev Event) error {
	changed := false
	t.agent.subagentMu.Lock()
	switch ev.Type {
	case "turn_start":
		if data, ok := ev.Data.(map[string]int); ok && data["step"] > 0 {
			t.streamRenderer.resetTurn()
			if data["step"] > 1 {
				t.liveBuf.ensureBoundary()
			}
			t.active.Step, t.active.CurrentTool, t.rec.Step = data["step"], "waiting", data["step"]
			changed = true
		}
	case "tool_execution_start":
		if ev.ToolCall != nil {
			name := domaintool.NormalizeName(ev.ToolCall.Function.Name)
			id := ev.ToolCall.ID
			if id == "" {
				t.emptyIDSeq++
				id = fmt.Sprintf("\x00%s#%d", name, t.emptyIDSeq)
				t.emptyIDQueues[name] = append(t.emptyIDQueues[name], id)
			}
			if _, exists := t.activeTools[id]; !exists {
				t.activeOrder = append(t.activeOrder, id)
			}
			t.activeTools[id] = name
			t.active.ToolCalls++
			t.rec.ToolCalls++
			t.syncToolLabelLocked()
			label := "→ " + name
			if target := compactSubagentToolTarget(ev.ToolCall.Function.Arguments); target != "" {
				label += " " + target
			}
			t.liveBuf.appendLine(label)
			changed = true
		}
	case "tool_execution_end":
		if ev.ToolCall != nil {
			id := ev.ToolCall.ID
			if id == "" {
				name := domaintool.NormalizeName(ev.ToolCall.Function.Name)
				if q := t.emptyIDQueues[name]; len(q) > 0 {
					id = q[0]
					if len(q) == 1 {
						delete(t.emptyIDQueues, name)
					} else {
						t.emptyIDQueues[name] = q[1:]
					}
				} else {
					id = name
				}
			}
			delete(t.activeTools, id)
			t.activeOrder = slices.DeleteFunc(t.activeOrder, func(s string) bool { return s == id })
		} else {
			clear(t.activeTools)
			clear(t.emptyIDQueues)
			t.activeOrder = nil
		}
		if ev.IsError {
			t.active.ToolErrors++
			t.rec.ToolErrors++
		}
		t.syncToolLabelLocked()
		changed = true
	case "message_end":
		if ev.Message != nil && ev.Message.Role == "assistant" {
			t.rec.PromptTokens += ev.Message.PromptTokens
			t.rec.CompletionTokens += ev.Message.CompletionTokens
			t.rec.CacheReadTokens += ev.Message.CacheReadTokens
			t.rec.CacheWriteTokens += ev.Message.CacheWriteTokens
			if ev.Message.Cost != nil {
				t.rec.Cost += *ev.Message.Cost
			} else if ev.Message.Usage != nil && ev.Message.Usage.Cost != nil {
				t.rec.Cost += *ev.Message.Usage.Cost
			}
			stepTokens := ev.Message.PromptTokens + ev.Message.CompletionTokens
			if stepTokens == 0 {
				stepTokens = EstimateMessageTokens(*ev.Message)
			}
			if stepTokens > 0 {
				t.trackedTokens.Add(int64(stepTokens))
			}
			used, _ := run.TotalTokenBudgetUsage(childCtx)
			used = max(used, int(t.trackedTokens.Load()))
			t.active.TokensUsed, t.rec.TokensUsed = used, used
			changed = true
		}
	}
	t.agent.subagentMu.Unlock()
	if changed {
		t.publishStatus()
	}
	return nil
}

func (t *subagentRunTracker) startTicker(childCtx context.Context) func() {
	stopTicker := make(chan struct{})
	tickerDone := make(chan struct{})
	go func() {
		defer close(tickerDone)
		ticker := time.NewTicker(150 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stopTicker:
				return
			case <-ticker.C:
				if used, _ := run.TotalTokenBudgetUsage(childCtx); used > 0 {
					t.agent.subagentMu.Lock()
					if used > t.active.TokensUsed {
						t.active.TokensUsed, t.rec.TokensUsed = used, used
					}
					t.agent.subagentMu.Unlock()
				}
				t.publishStatus()
			}
		}
	}()
	return func() {
		close(stopTicker)
		<-tickerDone
	}
}

func (t *subagentRunTracker) finalize(child *Agent, childCtx context.Context, childMsgs []db.Message, allowlist []string, turns int, runErr error, ctxCancelled bool) error {
	used, _ := run.TotalTokenBudgetUsage(childCtx)
	used = max(used, int(t.trackedTokens.Load()))
	childSummary := child.summarizeMessagesUsage(childMsgs, false, true, allowlist)
	t.agent.subagentMu.Lock()
	if turns > t.rec.Step {
		t.rec.Step = turns
	}
	// Backfill usage from the child transcript when the subagent's provider
	// omitted usage or when an internal compaction summary call was not emitted
	// as a message_end event.
	if childSummary.Input+childSummary.Output > t.rec.PromptTokens+t.rec.CompletionTokens {
		t.rec.PromptTokens = max(t.rec.PromptTokens, childSummary.Input)
		t.rec.CompletionTokens = max(t.rec.CompletionTokens, childSummary.Output)
		t.rec.CacheReadTokens = max(t.rec.CacheReadTokens, childSummary.CacheRead)
		t.rec.CacheWriteTokens = max(t.rec.CacheWriteTokens, childSummary.CacheWrite)
		if childSummary.CostKnown && childSummary.Cost > t.rec.Cost {
			t.rec.Cost = childSummary.Cost
		}
		if childSummary.Estimated {
			t.rec.Estimated = true
		}
	}
	used = max(used, t.rec.PromptTokens+t.rec.CompletionTokens)
	if used > t.rec.TokensUsed {
		t.rec.TokensUsed = used
	}
	toolCalls := t.rec.ToolCalls
	t.agent.subagentMu.Unlock()

	finalOutput := extractSubagentFinalOutput(childMsgs)
	status := "completed"
	if runErr != nil {
		if ctxCancelled {
			status = "cancelled"
		} else {
			status = "failed"
		}
	}
	t.agent.finishSubagentRecord(t.rec, status, finalOutput, runErr, childMsgs)
	if runErr == nil {
		return nil
	}
	if toolCalls > 0 && strings.Contains(runErr.Error(), "reasoning step budget reached") {
		if finalOutput != "" && finalOutput != noSubagentFinalOutput {
			return fmt.Errorf("subagent %s (%s) stopped (%w after %d tool call(s); omit max_steps or increase it so the subagent can report its final answer): %s", t.rec.ID, t.rec.Name, runErr, toolCalls, finalOutput)
		}
		return fmt.Errorf("subagent %s (%s) stopped (%w after %d tool call(s); omit max_steps or increase it so the subagent can report its final answer)", t.rec.ID, t.rec.Name, runErr, toolCalls)
	}
	if finalOutput != "" && finalOutput != noSubagentFinalOutput {
		return fmt.Errorf("subagent %s (%s) stopped (%w): %s", t.rec.ID, t.rec.Name, runErr, finalOutput)
	}
	return fmt.Errorf("subagent %s (%s) failed: %w", t.rec.ID, t.rec.Name, runErr)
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
	tracker := &subagentRunTracker{
		agent:         a,
		rec:           rec,
		active:        activeInfo,
		callID:        req.CallID,
		activeTools:   make(map[string]string),
		emptyIDQueues: make(map[string][]string),
	}
	tracker.streamRenderer = &subagentStreamRenderer{
		buf:          &tracker.liveBuf,
		showThinking: a.ShouldShowThinking(),
		onPhase:      tracker.setPhase,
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
	activeCount, totalCount := len(a.subagentActive), len(a.subagentRuns)
	a.subagentMu.Unlock()
	if u, ok := a.UI.(interface{ UpdateSubagentsStatus(int, int) }); ok {
		u.UpdateSubagentsStatus(activeCount, totalCount)
	}
	a.exposeDiscoveredTools(ctx, "inspect_subagent")
	tracker.publishStatus()

	defer func() {
		a.subagentMu.Lock()
		delete(a.subagentActive, runID)
		delete(a.subagentLiveTranscript, runID)
		activeCount, totalCount := len(a.subagentActive), len(a.subagentRuns)
		a.subagentMu.Unlock()
		if u, ok := a.UI.(interface{ UpdateSubagentsStatus(int, int) }); ok {
			u.UpdateSubagentsStatus(activeCount, totalCount)
		}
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

	child, childCfg, appliedProvider, err := a.prepareSubagentChild(spec, preloadedSkills, tracker.streamRenderer)
	if err != nil {
		a.finishSubagentRecord(rec, "failed", "", err, nil)
		return rec, err
	}
	defer func() {
		child.KillAllTasks()
		if child.CancelLifetime != nil {
			child.CancelLifetime()
		}
	}()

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
	tracker.publishStatus()

	var childMsgs []db.Message
	a.subagentMu.Lock()
	if a.subagentLiveTranscript == nil {
		a.subagentLiveTranscript = make(map[string]func() []db.Message)
	}
	a.subagentLiveTranscript[runID] = func() []db.Message {
		child.MessagesMu.RLock()
		defer child.MessagesMu.RUnlock()
		return message.CloneAll(childMsgs)
	}
	a.subagentMu.Unlock()

	child.EventSink = func(ev Event) error { return tracker.handleEvent(childCtx, ev) }
	// Keep live elapsed time and streamed output ticking while waiting on LLM/tool calls.
	stopTicker := tracker.startTicker(childCtx)

	result, runErr := child.RunAgentLoop(childCtx, &tracker.liveBuf, &childMsgs, req.Prompt, allowlist, style.GetTheme("plain"), true, "")
	stopTicker()

	return rec, tracker.finalize(child, childCtx, childMsgs, allowlist, result.Turns, runErr, ctx.Err() != nil)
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

const noSubagentFinalOutput = "(subagent finished with no final text output)"

func extractSubagentFinalOutput(messages []db.Message) string {
	for i := len(messages) - 1; i >= 0; i-- {
		m := messages[i]
		if m.Role == "assistant" && strings.TrimSpace(m.Content) != "" {
			return strings.TrimSpace(m.Content)
		}
	}
	return noSubagentFinalOutput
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
	if rec.ToolCalls > 0 {
		if rec.ToolCalls == 1 {
			meta = append(meta, "1 tool")
		} else {
			meta = append(meta, fmt.Sprintf("%d tools", rec.ToolCalls))
		}
	}
	if rec.MaxTokens > 0 {
		meta = append(meta, fmt.Sprintf("~%s/%s tok", formatCompactSubagentTokens(rec.TokensUsed), formatCompactSubagentTokens(rec.MaxTokens)))
	} else if rec.TokensUsed > 0 {
		meta = append(meta, fmt.Sprintf("~%s tok", formatCompactSubagentTokens(rec.TokensUsed)))
	}
	if rec.PromptTokens > 0 || rec.CompletionTokens > 0 {
		breakdown := fmt.Sprintf("↑%s ↓%s", formatCompactSubagentTokens(rec.PromptTokens), formatCompactSubagentTokens(rec.CompletionTokens))
		if rec.CacheReadTokens > 0 {
			breakdown = fmt.Sprintf("↑%s (%s cached) ↓%s", formatCompactSubagentTokens(rec.PromptTokens), formatCompactSubagentTokens(rec.CacheReadTokens), formatCompactSubagentTokens(rec.CompletionTokens))
		}
		meta = append(meta, breakdown)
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

func (a *Agent) preloadedSkillList() []tool.Skill {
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
	if cfg.DefaultMaxSteps > 0 {
		fmt.Fprintf(&b, " Default max steps: %d.", cfg.DefaultMaxSteps)
	}
	b.WriteString(" Omit max_tokens and max_steps unless intentionally tightening them; max_tokens is a cumulative input+tools+output budget (not per-reply completion length), and max_steps counts each LLM turn.")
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
