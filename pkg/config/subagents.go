package config

import (
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// SubagentProfile defines a reusable, configurable subagent template persisted
// in config.json and editable via /agent.
type SubagentProfile struct {
	Name            string   `json:"name"`
	Description     string   `json:"description,omitempty"`
	SystemPrompt    string   `json:"system_prompt,omitempty"`
	TaskKind        string   `json:"task_kind,omitempty"`        // research, code, review, verify, custom
	ExecutionMode   string   `json:"execution_mode,omitempty"`   // inherit, sequential, parallel
	Tools           []string `json:"tools,omitempty"`            // explicit tool allowlist (overrides TaskKind defaults)
	Skills          []string `json:"skills,omitempty"`           // exact registered skill names preloaded into child
	MaxTokens       int      `json:"max_tokens,omitempty"`       // total token budget for one run (0 = inherit default)
	MaxSteps        int      `json:"max_steps,omitempty"`        // reasoning step limit (0 = inherit default)
	Timeout         int      `json:"timeout,omitempty"`          // timeout in seconds (0 = inherit default)
	Model           string   `json:"model,omitempty"`            // optional model override
	Provider        string   `json:"provider,omitempty"`         // optional saved /provider name override
	Endpoint        string   `json:"endpoint,omitempty"`         // optional direct OpenAI-compatible/vLLM endpoint URL
	APIKey          string   `json:"api_key,omitempty"`          // optional API key or env:$VAR reference for custom endpoint
	ReasoningEffort string   `json:"reasoning_effort,omitempty"` // optional reasoning override
	ReadOnly        bool     `json:"read_only,omitempty"`        // force read-only tool policy
}

// SubagentsConfig controls subagent orchestration mode, concurrency, budgets,
// and saved profiles.
type SubagentsConfig struct {
	Enabled           bool                       `json:"enabled"`
	ActiveProfile     string                     `json:"active_profile,omitempty"` // active main agent profile name ("" = default)
	ExecutionMode     string                     `json:"execution_mode,omitempty"` // sequential (Ansible turn-by-turn) or parallel (like tools)
	MaxParallel       int                        `json:"max_parallel,omitempty"`
	ParallelInference bool                       `json:"parallel_inference,omitempty"`
	MaxDepth          int                        `json:"max_depth,omitempty"`
	DefaultMaxTokens  int                        `json:"default_max_tokens,omitempty"`
	DefaultMaxSteps   int                        `json:"default_max_steps,omitempty"`
	DefaultTimeout    int                        `json:"default_timeout,omitempty"`
	Profiles          map[string]SubagentProfile `json:"profiles,omitempty"`
}

func DefaultSubagentsConfig() SubagentsConfig {
	return SubagentsConfig{
		Enabled:           true,
		ExecutionMode:     "sequential",
		MaxParallel:       4,
		ParallelInference: false,
		MaxDepth:          1,
		DefaultMaxTokens:  128000,
		DefaultMaxSteps:   15,
		DefaultTimeout:    300,
		Profiles:          make(map[string]SubagentProfile),
	}
}

func SubagentTaskKinds() []string {
	return []string{"research", "code", "review", "verify", "custom"}
}

func SubagentExecutionModes() []string {
	return []string{"sequential", "parallel"}
}

func ProfileExecutionModes() []string {
	return []string{"inherit", "sequential", "parallel"}
}

func NormalizeSubagentTaskKind(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "code", "implement", "edit", "build", "fix":
		return "code"
	case "research", "explore", "inspect", "read", "search":
		return "research"
	case "review", "audit", "analyze":
		return "review"
	case "verify", "test", "check":
		return "verify"
	case "custom":
		return "custom"
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

func IsValidSubagentTaskKind(kind string) bool {
	return slices.Contains(SubagentTaskKinds(), strings.ToLower(strings.TrimSpace(kind)))
}

func NormalizeSubagentExecutionMode(raw string, allowInherit bool) (string, error) {
	v := strings.ToLower(strings.TrimSpace(raw))
	switch v {
	case "":
		if allowInherit {
			return "inherit", nil
		}
		return "sequential", nil
	case "sequential", "seq", "ansible", "serial", "one-by-one":
		return "sequential", nil
	case "parallel", "par", "concurrent":
		return "parallel", nil
	case "inherit":
		if allowInherit {
			return "inherit", nil
		}
	}
	if allowInherit {
		return "", fmt.Errorf("execution_mode must be inherit, sequential, or parallel")
	}
	return "", fmt.Errorf("execution_mode must be sequential or parallel")
}

// IsReadOnlyTaskKind reports whether a task kind defaults to read-only tools.
func IsReadOnlyTaskKind(kind string) bool {
	switch NormalizeSubagentTaskKind(kind) {
	case "research", "review":
		return true
	default:
		return false
	}
}

// ToolsForTaskKind returns the default tool allowlist for a task kind.
// Nil means inherit all non-restricted parent tools.
func ToolsForTaskKind(kind string, readOnly bool) []string {
	if readOnly || IsReadOnlyTaskKind(kind) {
		return []string{"read", "grep", "find_files", "list_directory", "load_skill"}
	}
	switch NormalizeSubagentTaskKind(kind) {
	case "verify":
		return []string{"read", "grep", "find_files", "list_directory", "bash", "load_skill"}
	case "code":
		return []string{"read", "edit", "write", "grep", "find_files", "list_directory", "bash", "load_skill"}
	default:
		return nil
	}
}

func (s *SubagentsConfig) Normalize() {
	if s == nil {
		return
	}
	s.ActiveProfile = strings.TrimSpace(s.ActiveProfile)
	if mode, err := NormalizeSubagentExecutionMode(s.ExecutionMode, false); err == nil {
		s.ExecutionMode = mode
	} else {
		s.ExecutionMode = "sequential"
	}
	if s.MaxParallel <= 0 {
		s.MaxParallel = 4
	}
	if s.MaxDepth < 0 {
		s.MaxDepth = 0
	}
	if s.DefaultMaxSteps <= 0 {
		s.DefaultMaxSteps = 15
	}
	if s.DefaultTimeout <= 0 {
		s.DefaultTimeout = 300
	}
	if s.Profiles == nil {
		s.Profiles = make(map[string]SubagentProfile)
	}
	for k, p := range s.Profiles {
		if strings.TrimSpace(p.Name) == "" {
			p.Name = k
		}
		if p.TaskKind == "" {
			p.TaskKind = "code"
		} else if IsValidSubagentTaskKind(NormalizeSubagentTaskKind(p.TaskKind)) {
			p.TaskKind = NormalizeSubagentTaskKind(p.TaskKind)
		}
		if mode, err := NormalizeSubagentExecutionMode(p.ExecutionMode, true); err == nil {
			p.ExecutionMode = mode
		}
		p.Provider = strings.TrimSpace(p.Provider)
		p.Endpoint = strings.TrimSpace(p.Endpoint)
		p.APIKey = strings.TrimSpace(p.APIKey)
		p.Model = strings.TrimSpace(p.Model)
		if IsReadOnlyTaskKind(p.TaskKind) {
			p.ReadOnly = true
		}
		s.Profiles[k] = p
	}
}

// ValidateSubagentEndpoint checks that a custom subagent endpoint URL uses http(s) with a host.
func ValidateSubagentEndpoint(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("endpoint must be a valid http:// or https:// URL")
	}
	return nil
}

func (s *SubagentsConfig) Validate() error {
	if s == nil {
		return nil
	}
	if s.ExecutionMode != "" {
		if _, err := NormalizeSubagentExecutionMode(s.ExecutionMode, false); err != nil {
			return fmt.Errorf("subagents.execution_mode: %w", err)
		}
	}
	if s.MaxParallel < 0 || s.MaxParallel > 32 {
		return fmt.Errorf("subagents.max_parallel must be between 0 and 32")
	}
	if s.MaxDepth < 0 || s.MaxDepth > 4 {
		return fmt.Errorf("subagents.max_depth must be between 0 and 4")
	}
	if s.DefaultMaxTokens < 0 {
		return fmt.Errorf("subagents.default_max_tokens must be nonnegative")
	}
	if s.DefaultMaxSteps < 0 || s.DefaultMaxSteps > 200 {
		return fmt.Errorf("subagents.default_max_steps must be between 0 and 200")
	}
	if err := validateTimeoutValue("subagents.default_timeout", int64(s.DefaultTimeout)); err != nil {
		return err
	}
	for name, p := range s.Profiles {
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("subagents.profiles: profile name cannot be empty")
		}
		if p.TaskKind != "" && !IsValidSubagentTaskKind(NormalizeSubagentTaskKind(p.TaskKind)) {
			return fmt.Errorf("subagents.profiles.%s.task_kind must be one of: %s", name, strings.Join(SubagentTaskKinds(), ", "))
		}
		if p.ExecutionMode != "" {
			if _, err := NormalizeSubagentExecutionMode(p.ExecutionMode, true); err != nil {
				return fmt.Errorf("subagents.profiles.%s.%w", name, err)
			}
		}
		if p.MaxTokens < 0 {
			return fmt.Errorf("subagents.profiles.%s.max_tokens must be nonnegative", name)
		}
		if p.MaxSteps < 0 || p.MaxSteps > 200 {
			return fmt.Errorf("subagents.profiles.%s.max_steps must be between 0 and 200", name)
		}
		if err := validateTimeoutValue("subagents.profiles."+name+".timeout", int64(p.Timeout)); err != nil {
			return err
		}
		if p.ReasoningEffort != "" {
			if _, err := ParseReasoningEffort(p.ReasoningEffort); err != nil {
				return fmt.Errorf("subagents.profiles.%s.reasoning_effort: %w", name, err)
			}
		}
		if err := ValidateSubagentEndpoint(p.Endpoint); err != nil {
			return fmt.Errorf("subagents.profiles.%s.%w", name, err)
		}
	}
	if s.ActiveProfile != "" {
		if _, ok := s.Profiles[s.ActiveProfile]; !ok {
			return fmt.Errorf("subagents.active_profile %q does not match any saved profile", s.ActiveProfile)
		}
	}
	return nil
}

// ActiveAgentProfile returns the currently selected main agent profile, if any.
func (cfg *Config) ActiveAgentProfile() (SubagentProfile, bool) {
	if cfg == nil {
		return SubagentProfile{}, false
	}
	name := strings.TrimSpace(cfg.Subagents.ActiveProfile)
	if name == "" || len(cfg.Subagents.Profiles) == 0 {
		return SubagentProfile{}, false
	}
	prof, ok := cfg.Subagents.Profiles[name]
	return prof, ok
}

// ApplyAgentProfile switches the active main agent profile (""/"default"/"none"
// clears back to the default agent). When the target profile pins provider,
// model, or reasoning effort, those settings are applied to cfg as well.
func (cfg *Config) ApplyAgentProfile(rawName string) error {
	if cfg == nil {
		return fmt.Errorf("config is nil")
	}
	name := strings.TrimSpace(rawName)
	if name == "" || strings.EqualFold(name, "default") || strings.EqualFold(name, "none") {
		cfg.Subagents.ActiveProfile = ""
		return nil
	}
	var matchedKey string
	var matched SubagentProfile
	if p, ok := cfg.Subagents.Profiles[name]; ok {
		matchedKey, matched = name, p
	} else {
		for k, p := range cfg.Subagents.Profiles {
			if strings.EqualFold(k, name) {
				matchedKey, matched = k, p
				break
			}
		}
	}
	if matchedKey == "" {
		return fmt.Errorf("agent profile %q not found", name)
	}
	if matched.Provider != "" {
		if err := cfg.ActivateProvider(matched.Provider); err != nil {
			return fmt.Errorf("activate profile %q provider: %w", matchedKey, err)
		}
	}
	if matched.Model != "" {
		cfg.Model = matched.Model
		cfg.UpdateActiveProvider()
	}
	if matched.ReasoningEffort != "" {
		effort, err := ParseReasoningEffort(matched.ReasoningEffort)
		if err != nil {
			return fmt.Errorf("profile %q reasoning_effort: %w", matchedKey, err)
		}
		cfg.ReasoningEffort = effort
	}
	cfg.Subagents.ActiveProfile = matchedKey
	return nil
}

func CopySubagentProfiles(src map[string]SubagentProfile) map[string]SubagentProfile {
	if src == nil {
		return make(map[string]SubagentProfile)
	}
	out := make(map[string]SubagentProfile, len(src))
	for k, p := range src {
		cp := p
		if p.Tools != nil {
			cp.Tools = slices.Clone(p.Tools)
		}
		if p.Skills != nil {
			cp.Skills = slices.Clone(p.Skills)
		}
		out[k] = cp
	}
	return out
}

func SubagentSettingKeys() []string {
	keys := []string{
		"subagents.enabled",
		"subagents.execution_mode",
		"subagents.max_parallel",
		"subagents.parallel_inference",
		"subagents.max_depth",
		"subagents.default_max_tokens",
		"subagents.default_max_steps",
		"subagents.default_timeout",
	}
	slices.Sort(keys)
	return keys
}

func (cfg *Config) SubagentSettingValue(key string) (string, error) {
	if cfg == nil {
		return "", fmt.Errorf("config is nil")
	}
	norm := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(key)), "subagents.")
	switch norm {
	case "enabled":
		return strconv.FormatBool(cfg.Subagents.Enabled), nil
	case "active_profile", "active":
		return cfg.Subagents.ActiveProfile, nil
	case "execution_mode", "mode":
		return cfg.Subagents.ExecutionMode, nil
	case "max_parallel":
		return strconv.Itoa(cfg.Subagents.MaxParallel), nil
	case "parallel_inference":
		return strconv.FormatBool(cfg.Subagents.ParallelInference), nil
	case "max_depth":
		return strconv.Itoa(cfg.Subagents.MaxDepth), nil
	case "default_max_tokens":
		return strconv.Itoa(cfg.Subagents.DefaultMaxTokens), nil
	case "default_max_steps":
		return strconv.Itoa(cfg.Subagents.DefaultMaxSteps), nil
	case "default_timeout":
		return strconv.Itoa(cfg.Subagents.DefaultTimeout), nil
	default:
		return "", fmt.Errorf("unknown subagents setting: %s", key)
	}
}

func (cfg *Config) SetSubagentValue(key, raw string) error {
	if cfg == nil {
		return fmt.Errorf("config is nil")
	}
	norm := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(key)), "subagents.")
	candidate := cfg.Subagents
	switch norm {
	case "enabled":
		v, err := ParseBoolValue(raw)
		if err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
		candidate.Enabled = v
	case "active_profile", "active":
		next := *cfg
		next.Subagents = candidate
		next.Subagents.Profiles = CopySubagentProfiles(cfg.Subagents.Profiles)
		if err := next.ApplyAgentProfile(raw); err != nil {
			return err
		}
		next.Subagents.Normalize()
		*cfg = next
		return nil
	case "execution_mode", "mode":
		mode, err := NormalizeSubagentExecutionMode(raw, false)
		if err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
		candidate.ExecutionMode = mode
	case "max_parallel":
		v, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil {
			return fmt.Errorf("%s: invalid integer", key)
		}
		candidate.MaxParallel = v
	case "parallel_inference":
		v, err := ParseBoolValue(raw)
		if err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
		candidate.ParallelInference = v
	case "max_depth":
		v, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil {
			return fmt.Errorf("%s: invalid integer", key)
		}
		candidate.MaxDepth = v
	case "default_max_tokens":
		v, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil {
			return fmt.Errorf("%s: invalid integer", key)
		}
		candidate.DefaultMaxTokens = v
	case "default_max_steps":
		v, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil {
			return fmt.Errorf("%s: invalid integer", key)
		}
		candidate.DefaultMaxSteps = v
	case "default_timeout":
		v, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil {
			return fmt.Errorf("%s: invalid integer", key)
		}
		candidate.DefaultTimeout = v
	default:
		return fmt.Errorf("unknown subagents setting: %s", key)
	}
	if err := candidate.Validate(); err != nil {
		return err
	}
	candidate.Normalize()
	cfg.Subagents = candidate
	return nil
}

func FormatSubagentsSummary(s SubagentsConfig) string {
	if !s.Enabled || s.MaxDepth <= 0 {
		return "disabled"
	}
	mode := s.ExecutionMode
	if mode == "" {
		mode = "sequential"
	}
	if mode == "parallel" {
		mode = fmt.Sprintf("parallel (x%d)", max(1, s.MaxParallel))
	} else {
		mode = "sequential (ansible)"
	}
	return fmt.Sprintf("%s · %d profiles", mode, len(s.Profiles))
}
