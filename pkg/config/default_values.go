package config

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"

	"loop/pkg/domain/limits"
)

const (
	defaultMaxReasoningSteps   = 100
	defaultMaxCompletionTokens = DefaultMaxCompletionTokens
	defaultContextWindowLimit  = DefaultContextWindowLimit
	defaultMinContextWindow    = DefaultMinContextWindow
)

func resolveDefaultSkillsDir() string {
	if _, err := os.Stat("/workspace/agent/skills"); err == nil {
		return "/workspace/agent/skills"
	}
	if _, err := os.Stat("skills"); err == nil {
		return "skills"
	}
	homeDir, _ := os.UserHomeDir()
	return filepath.Join(homeDir, ".loop", "skills")
}

func DefaultConfig() *Config {
	rawEnvKey := os.Getenv("OPENAI_API_KEY")
	apiKey := ""
	if rawEnvKey != "" {
		apiKey = "env:OPENAI_API_KEY"
	}
	endpoint := os.Getenv("OPENAI_API_BASE")
	if endpoint == "" {
		endpoint = "http://localhost:8080"
	}

	model := "llama-3-instruct"
	if rawEnvKey != "" && os.Getenv("OPENAI_API_BASE") == "" {
		endpoint = "http://openai-compatible.local"
		model = "gpt-4-turbo"
	}

	return &Config{
		UIConfig: UIConfig{
			PromptMaxLines:     8,
			ShowThinking:       false,
			MarkdownRender:     true,
			BashSyntaxColor:    true,
			CollapseResults:    false,
			HistoryPageSize:    500,
			ShowTokens:         true,
			ShowCost:           true,
			Currency:           "$",
			ShowWorkspace:      true,
			ShowSession:        true,
			ShowReasoningBadge: true,
			ShowCollapseBadge:  true,
			ShowGitBranch:      true,
			ShowStickyQuestion: true,
			ShowAutoBadge:      true,
			HoverTooltips:      true,
			NativeScroll:       false,
			Theme:              "studio",
			SyntaxTheme:        "auto",
			StreamWrites:       true,
			MaxPasteLines:      80,
			MaxPasteChars:      8000,
		},
		InferenceConfig: InferenceConfig{
			Endpoint:            endpoint,
			APIKey:              apiKey,
			Model:               model,
			Temperature:         0.2,
			FrequencyPenalty:    .2,
			ReasoningEffort:     "off",
			Providers:           make(map[string]ProviderConfig),
			MaxCompletionTokens: defaultMaxCompletionTokens,
			Timeout:             120,
		},
		ContextConfig: ContextConfig{
			MaxReasoningSteps:    defaultMaxReasoningSteps,
			AdaptiveSteps:        true,
			ContextWindowLimit:   defaultContextWindowLimit,
			AutoAdaptContext:     true,
			HistoryCompression:   "safe",
			MinContextWindow:     defaultMinContextWindow,
			CompressionThreshold: 0.85,
		},
		SafetyConfig: SafetyConfig{
			DirectCommands:           false,
			ParallelToolCalls:        true,
			FileObservationGuard:     true,
			MaxToolOutputBytes:       limits.DefaultRetainedOutputBytes,
			RepeatReminderThresholds: []int{3, 5},
			RepeatGuardLimit:         10,
			PersistentBash:           true,
			AtomicWrites:             true,
			AskUserMode:              "interactive",
		},
		TLSConfig: TLSConfig{
			TLSVerify: true,
		},
		ResourceConfig: ResourceConfig{
			ContextFiles: true,
			SkillsDir:    resolveDefaultSkillsDir(),
			MCPServers:   make(map[string]MCPServerConfig),
		},
		ProjectResources: true,
		Limits:           limits.Defaults(),
		Crypt:            DefaultCryptConfig(),
		Subagents:        DefaultSubagentsConfig(),
	}
}

func (cfg *Config) defaultProviderProfile(name string) ProviderConfig {
	return ProviderConfig{
		Name:     name,
		Endpoint: cfg.Endpoint,
		APIKey:   cfg.APIKey,
		Model:    cfg.Model,
		Timeout:  cfg.Timeout,
	}
}

func (cfg *Config) applyDefaults() {
	if cfg.PromptMaxLines <= 0 {
		cfg.PromptMaxLines = 8
	}
	// Older releases persisted the built-in prompt on first launch. Match
	// the exact default from 95bf0da87393 so edited copies remain overrides.
	const previousDefault = "fa81aa8ed55fa144e905eb0261a58598583fc0c541e85b1f48300381f082bc09"
	if cfg.SystemInstruction != "" && fmt.Sprintf("%x", sha256.Sum256([]byte(cfg.SystemInstruction))) == previousDefault {
		cfg.SystemInstruction = ""
	}
	if cfg.APIKey == "" {
		if os.Getenv("OPENAI_API_KEY") != "" {
			cfg.APIKey = "env:OPENAI_API_KEY"
		}
	}
	if cfg.SkillsDir == "" {
		cfg.SkillsDir = resolveDefaultSkillsDir()
	}
	if cfg.MCPServers == nil {
		cfg.MCPServers = make(map[string]MCPServerConfig)
	}
	if cfg.Providers == nil {
		cfg.Providers = make(map[string]ProviderConfig)
	}
	if cfg.MaxReasoningSteps == 0 {
		cfg.MaxReasoningSteps = defaultMaxReasoningSteps
	}
	if cfg.ContextWindowLimit == 0 {
		cfg.ContextWindowLimit = defaultContextWindowLimit
	}
	if cfg.MinContextWindow <= 0 {
		cfg.MinContextWindow = defaultMinContextWindow
	}
	if cfg.HistoryCompression == "" {
		cfg.HistoryCompression = "safe"
	}
	if cfg.CompressionThreshold == 0.0 {
		cfg.CompressionThreshold = 0.85
	}
	if cfg.MaxPasteLines <= 0 {
		cfg.MaxPasteLines = 80
	}
	if cfg.MaxPasteChars <= 0 {
		cfg.MaxPasteChars = 8000
	}
	if cfg.ReasoningEffort == "" {
		cfg.ReasoningEffort = "off"
	}
	if cfg.SyntaxTheme == "" {
		cfg.SyntaxTheme = "auto"
	}
	cfg.Currency = NormalizeCurrency(cfg.Currency)
	if cfg.MaxCompletionTokens == 0 {
		cfg.MaxCompletionTokens = defaultMaxCompletionTokens
	}
	cfg.Limits = limits.Resolve(cfg.Limits)
	cfg.Crypt.normalize()
	cfg.Subagents.Normalize()
	cfg.NormalizeSafety()
}

func (cfg *Config) ensureDefaultProvider() {
	if cfg.Providers == nil {
		cfg.Providers = make(map[string]ProviderConfig)
	}
	if cfg.ActiveProvider == "" || cfg.ActiveProvider == "default" {
		if _, exists := cfg.Providers["default"]; !exists {
			cfg.ActiveProvider = "default"
			cfg.Providers["default"] = cfg.defaultProviderProfile("default")
		}
	}
}
