package agent

import (
	"fmt"
	"reflect"

	"loop/pkg/config"
	"loop/pkg/domain/limits"
)

// ConfigurationController coordinates changes with the session that owns execution.
type ConfigurationController interface {
	UpdateConfig(*config.Config) error
}

type MCPConfigurationController interface {
	UpdateConfigAndReconnect(*config.Config) error
}

func (a *Agent) UpdateConfigAndReconnect(next *config.Config) error {
	if a == nil {
		return fmt.Errorf("agent is unavailable")
	}
	if controller, ok := a.ConfigControl.(MCPConfigurationController); ok {
		return controller.UpdateConfigAndReconnect(next)
	}
	if a.ConfigControl != nil {
		return fmt.Errorf("configuration controller does not support MCP reconnect")
	}
	return a.ApplyConfigAndReconnect(next)
}

// Configuration returns a snapshot that callers can edit without changing live state.
func (a *Agent) Configuration() (*config.Config, error) {
	if a == nil {
		return nil, fmt.Errorf("agent is unavailable")
	}
	a.LLMProviderMu.RLock()
	defer a.LLMProviderMu.RUnlock()
	if a.Config == nil {
		return nil, fmt.Errorf("configuration is unavailable")
	}
	return config.Clone(a.Config)
}

// UpdateConfig uses the owning session's idle guard and settings checkpoint.
func (a *Agent) UpdateConfig(next *config.Config) error {
	if a == nil {
		return fmt.Errorf("agent is unavailable")
	}
	if a.ConfigControl != nil {
		return a.ConfigControl.UpdateConfig(next)
	}
	return a.ApplyConfig(next)
}

// LiveSettings are the controls that can change while a response is streaming.
// Execution settings continue through UpdateConfig and its session idle guard.
type LiveSettings struct {
	CollapseResults bool
	ShowThinking    bool
	GuidedMode      bool
	AutoApprove     bool
	ReasoningEffort string
	Theme           string
	SyntaxTheme     string
}

// LiveSettingsSnapshot is a thread-safe value copy of live and presentation settings.
type LiveSettingsSnapshot struct {
	CollapseResults    bool
	ShowThinking       bool
	GuidedMode         bool
	AutoApprove        bool
	ParallelToolCalls  bool
	BatchFailFast      bool
	ShowTokens         bool
	ShowWorkspace      bool
	ShowSession        bool
	ShowReasoningBadge bool
	ShowCollapseBadge  bool
	ShowGitBranch      bool
	ShowStickyQuestion bool
	ShowAutoBadge      bool
	HoverTooltips      bool
	NativeScroll       bool
	MarkdownRender     bool
	BashSyntaxColor    bool
	ShowMicroseconds   bool
	StreamWrites       bool
	ReasoningEffort    string
	Model              string
	Theme              string
	SyntaxTheme        string
	AskUserMode        string
	MaxSubagentDepth   int
}

// LiveSettings returns a synchronized snapshot of live settings, safe for
// concurrent readers and nil agents or configurations.
func (a *Agent) LiveSettings() LiveSettingsSnapshot {
	if a == nil {
		return LiveSettingsSnapshot{StreamWrites: true, ShowWorkspace: true, ShowSession: true, ShowReasoningBadge: true, ShowCollapseBadge: true, ShowGitBranch: true, ShowStickyQuestion: true, ShowAutoBadge: true, HoverTooltips: true, NativeScroll: false, BashSyntaxColor: true}
	}
	a.LLMProviderMu.RLock()
	defer a.LLMProviderMu.RUnlock()
	if a.Config == nil {
		return LiveSettingsSnapshot{StreamWrites: true, ShowWorkspace: true, ShowSession: true, ShowReasoningBadge: true, ShowCollapseBadge: true, ShowGitBranch: true, ShowStickyQuestion: true, ShowAutoBadge: true, HoverTooltips: true, NativeScroll: false, BashSyntaxColor: true}
	}
	cfg := a.Config
	return LiveSettingsSnapshot{
		CollapseResults:    cfg.CollapseResults,
		ShowThinking:       cfg.ShowThinking,
		GuidedMode:         cfg.GuidedMode,
		AutoApprove:        cfg.AutoApprove,
		ParallelToolCalls:  cfg.ParallelToolCalls,
		BatchFailFast:      cfg.BatchFailFast,
		ShowTokens:         cfg.ShowTokens,
		ShowWorkspace:      cfg.ShowWorkspace,
		ShowSession:        cfg.ShowSession,
		ShowReasoningBadge: cfg.ShowReasoningBadge,
		ShowCollapseBadge:  cfg.ShowCollapseBadge,
		ShowGitBranch:      cfg.ShowGitBranch,
		ShowStickyQuestion: cfg.ShowStickyQuestion,
		ShowAutoBadge:      cfg.ShowAutoBadge,
		HoverTooltips:      cfg.HoverTooltips,
		NativeScroll:       cfg.NativeScroll,
		MarkdownRender:     cfg.MarkdownRender,
		BashSyntaxColor:    cfg.BashSyntaxColor,
		ShowMicroseconds:   cfg.ShowMicroseconds,
		StreamWrites:       cfg.StreamWrites,
		ReasoningEffort:    cfg.ReasoningEffort,
		Model:              cfg.Model,
		Theme:              cfg.Theme,
		SyntaxTheme:        cfg.SyntaxTheme,
		AskUserMode:        cfg.AskUserMode,
		MaxSubagentDepth:   cfg.MaxSubagentDepth,
	}
}

// UpdateLiveSettings owns synchronization and policy side effects for shortcuts.
// Callbacks only edit the supplied values and must not call back into the agent.
func (a *Agent) UpdateLiveSettings(change func(*LiveSettings)) error {
	if a == nil || change == nil {
		return fmt.Errorf("configuration update is unavailable")
	}
	a.LLMProviderMu.Lock()
	if a.Config == nil {
		a.LLMProviderMu.Unlock()
		return fmt.Errorf("configuration is unavailable")
	}
	if a.Lifetime != nil && a.Lifetime.Err() != nil {
		err := a.Lifetime.Err()
		a.LLMProviderMu.Unlock()
		return err
	}
	cfg, err := config.Clone(a.Config)
	if err != nil {
		a.LLMProviderMu.Unlock()
		return err
	}
	next := LiveSettings{
		CollapseResults: cfg.CollapseResults,
		ShowThinking:    cfg.ShowThinking,
		GuidedMode:      cfg.GuidedMode,
		AutoApprove:     cfg.AutoApprove,
		ReasoningEffort: cfg.ReasoningEffort,
		Theme:           cfg.Theme,
		SyntaxTheme:     cfg.SyntaxTheme,
	}
	change(&next)
	if next.ReasoningEffort != cfg.ReasoningEffort {
		effort, err := config.ParseReasoningEffort(next.ReasoningEffort)
		if err != nil {
			a.LLMProviderMu.Unlock()
			return err
		}
		next.ReasoningEffort = effort
	}
	prevGuided := cfg.GuidedMode
	cfg.CollapseResults, cfg.ShowThinking = next.CollapseResults, next.ShowThinking
	cfg.GuidedMode, cfg.AutoApprove = next.GuidedMode, next.AutoApprove
	cfg.ReasoningEffort = next.ReasoningEffort
	cfg.Theme, cfg.SyntaxTheme = next.Theme, next.SyntaxTheme
	if next.GuidedMode {
		cfg.AutoApprove, cfg.ParallelToolCalls = false, false
	}
	a.Config = cfg
	a.ensureGuided().SetEnabled(next.GuidedMode)
	if next.GuidedMode != prevGuided {
		a.markSystemPromptDirty()
	}
	uiSink := a.UI
	a.LLMProviderMu.Unlock()
	if syncer, ok := uiSink.(interface{ SyncLiveConfig(*config.Config) }); ok {
		syncer.SyncLiveConfig(cfg)
	}
	return nil
}

// ApplyLiveConfigFields applies presentation and toggle settings from next
// while a foreground turn or compression is active, without acquiring the
// session's idle execution lock. It reports whether any live setting changed
// and whether next also contains structural/execution changes (such as model,
// provider, MCP, or native_scroll) that require an idle UpdateConfig.
func (a *Agent) ApplyLiveConfigFields(next *config.Config) (applied bool, hasStructural bool, err error) {
	if a == nil || next == nil {
		return false, false, fmt.Errorf("configuration update is unavailable")
	}
	normalizedNext, err := config.Clone(next)
	if err != nil {
		return false, false, err
	}
	if normalizedNext.ReasoningEffort != "" {
		effort, parseErr := config.ParseReasoningEffort(normalizedNext.ReasoningEffort)
		if parseErr != nil {
			return false, false, parseErr
		}
		normalizedNext.ReasoningEffort = effort
	}
	normalizedNext.NormalizeSafety()
	normalizedNext.Limits = limits.Resolve(normalizedNext.Limits)

	a.LLMProviderMu.Lock()
	if a.Config == nil {
		a.LLMProviderMu.Unlock()
		return false, false, fmt.Errorf("configuration is unavailable")
	}
	if a.Lifetime != nil && a.Lifetime.Err() != nil {
		err = a.Lifetime.Err()
		a.LLMProviderMu.Unlock()
		return false, false, err
	}
	cur, err := config.Clone(a.Config)
	if err != nil {
		a.LLMProviderMu.Unlock()
		return false, false, err
	}
	prev := a.Config
	prevGuided := cur.GuidedMode
	prevPromptState := livePromptState(cur)

	// UI & display settings (all except NativeScroll, which changes terminal mode).
	cur.CollapseResults = normalizedNext.CollapseResults
	cur.ShowThinking = normalizedNext.ShowThinking
	cur.Theme = normalizedNext.Theme
	cur.SyntaxTheme = normalizedNext.SyntaxTheme
	cur.BashSyntaxColor = normalizedNext.BashSyntaxColor
	cur.MarkdownRender = normalizedNext.MarkdownRender
	cur.ShowTokens = normalizedNext.ShowTokens
	cur.ShowWorkspace = normalizedNext.ShowWorkspace
	cur.ShowSession = normalizedNext.ShowSession
	cur.ShowReasoningBadge = normalizedNext.ShowReasoningBadge
	cur.ShowCollapseBadge = normalizedNext.ShowCollapseBadge
	cur.ShowGitBranch = normalizedNext.ShowGitBranch
	cur.ShowStickyQuestion = normalizedNext.ShowStickyQuestion
	cur.ShowAutoBadge = normalizedNext.ShowAutoBadge
	cur.HoverTooltips = normalizedNext.HoverTooltips
	cur.ShowMicroseconds = normalizedNext.ShowMicroseconds
	cur.StreamWrites = normalizedNext.StreamWrites
	cur.Logo = normalizedNext.Logo
	cur.ReducedMotion = normalizedNext.ReducedMotion
	cur.LogoBrightness = normalizedNext.LogoBrightness
	cur.PromptMaxLines = normalizedNext.PromptMaxLines
	cur.HistoryPageSize = normalizedNext.HistoryPageSize
	cur.MaxPasteLines = normalizedNext.MaxPasteLines
	cur.MaxPasteChars = normalizedNext.MaxPasteChars

	// Safe scalar inference settings (provider/endpoint/model/APIKey/capabilities stay structural).
	cur.ReasoningEffort = normalizedNext.ReasoningEffort
	cur.Temperature = normalizedNext.Temperature
	cur.FrequencyPenalty = normalizedNext.FrequencyPenalty
	cur.PresencePenalty = normalizedNext.PresencePenalty
	cur.MaxCompletionTokens = normalizedNext.MaxCompletionTokens
	cur.CompactPrompt = normalizedNext.CompactPrompt
	cur.ToolExposure = normalizedNext.ToolExposure
	cur.Timeout = normalizedNext.Timeout
	if cur.ActiveProvider != "" && cur.ActiveProvider == normalizedNext.ActiveProvider && cur.Providers != nil {
		if curProf, ok := cur.Providers[cur.ActiveProvider]; ok {
			if nextProf, okNext := normalizedNext.Providers[cur.ActiveProvider]; okNext && nextProf.Timeout == normalizedNext.Timeout {
				curProf.Timeout = normalizedNext.Timeout
				cur.Providers[cur.ActiveProvider] = curProf
			}
		}
	}
	cur.PromptCacheBreakpoints = normalizedNext.PromptCacheBreakpoints

	// Context, compression, step, and subagent budget settings.
	cur.MaxReasoningSteps = normalizedNext.MaxReasoningSteps
	cur.AdaptiveSteps = normalizedNext.AdaptiveSteps
	cur.SubagentTimeout = normalizedNext.SubagentTimeout
	cur.SubagentTokenBudget = normalizedNext.SubagentTokenBudget
	cur.MaxSubagentDepth = normalizedNext.MaxSubagentDepth
	cur.ContextWindowLimit = normalizedNext.ContextWindowLimit
	cur.ContextProfile = normalizedNext.ContextProfile
	cur.AutoAdaptContext = normalizedNext.AutoAdaptContext
	cur.HistoryCompression = normalizedNext.HistoryCompression
	cur.MinContextWindow = normalizedNext.MinContextWindow
	cur.CompressionThreshold = normalizedNext.CompressionThreshold
	cur.RecapInterval = normalizedNext.RecapInterval
	cur.Recap = normalizedNext.Recap

	// Behavior, execution guards, and memory settings (hooks & disabled_tools stay structural).
	cur.GuidedMode = normalizedNext.GuidedMode
	cur.AutoApprove = normalizedNext.AutoApprove
	cur.ParallelToolCalls = normalizedNext.ParallelToolCalls
	cur.BatchFailFast = normalizedNext.BatchFailFast
	cur.AskUserMode = normalizedNext.AskUserMode
	cur.DirectCommands = normalizedNext.DirectCommands
	cur.RepeatReminderThresholds = normalizedNext.RepeatReminderThresholds
	cur.RepeatGuardLimit = normalizedNext.RepeatGuardLimit
	cur.PersistentBash = normalizedNext.PersistentBash
	cur.AtomicWrites = normalizedNext.AtomicWrites
	cur.StrictSyntax = normalizedNext.StrictSyntax
	cur.FileObservationGuard = normalizedNext.FileObservationGuard
	cur.ShellTimeout = normalizedNext.ShellTimeout
	cur.ShellScanDefaults = normalizedNext.ShellScanDefaults
	cur.ExtensionTimeout = normalizedNext.ExtensionTimeout
	cur.MaxToolOutputBytes = normalizedNext.MaxToolOutputBytes
	cur.ContextFiles = normalizedNext.ContextFiles
	cur.MemoryPolicy = normalizedNext.MemoryPolicy
	cur.DebugLogPayloads = normalizedNext.DebugLogPayloads
	cur.Nostop = normalizedNext.Nostop
	cur.Limits = limits.Resolve(normalizedNext.Limits)
	cur.NormalizeSafety()

	if err = cur.ValidateSettings(); err != nil {
		a.LLMProviderMu.Unlock()
		return false, false, err
	}

	hasStructural = !reflect.DeepEqual(cur, normalizedNext)
	applied = !reflect.DeepEqual(prev, cur)
	var uiSink AgentUI
	if applied {
		a.Config = cur
		a.ensureGuided().SetEnabled(cur.GuidedMode)
		if a.FileObservations != nil {
			a.FileObservations.SetDisabled(!cur.FileObservationGuard)
		}
		if cur.GuidedMode != prevGuided || livePromptState(cur) != prevPromptState {
			a.markSystemPromptDirty()
		}
		uiSink = a.UI
	}
	a.LLMProviderMu.Unlock()
	if applied {
		limits.Set(cur.Limits)
		if dl := a.debugLogger(); dl != nil {
			dl.SetIncludePayloads(cur.DebugLogPayloads)
		}
		if syncer, ok := uiSink.(interface{ SyncLiveConfig(*config.Config) }); ok {
			syncer.SyncLiveConfig(cur)
		}
	}
	return applied, hasStructural, nil
}

type promptAffectingLiveState struct {
	compactPrompt      bool
	toolExposure       string
	contextFiles       bool
	memoryPolicy       string
	contextProfile     string
	contextWindowLimit int
	autoAdaptContext   bool
	minContextWindow   int
	recap              bool
	recapInterval      int
	askUserMode        string
	persistentBash     bool
	strictSyntax       bool
}

func livePromptState(cfg *config.Config) promptAffectingLiveState {
	if cfg == nil {
		return promptAffectingLiveState{}
	}
	return promptAffectingLiveState{
		compactPrompt:      cfg.CompactPrompt,
		toolExposure:       cfg.ToolExposure,
		contextFiles:       cfg.ContextFiles,
		memoryPolicy:       cfg.MemoryPolicy,
		contextProfile:     cfg.ContextProfile,
		contextWindowLimit: cfg.ContextWindowLimit,
		autoAdaptContext:   cfg.AutoAdaptContext,
		minContextWindow:   cfg.MinContextWindow,
		recap:              cfg.Recap,
		recapInterval:      cfg.RecapInterval,
		askUserMode:        cfg.AskUserMode,
		persistentBash:     cfg.PersistentBash,
		strictSyntax:       cfg.StrictSyntax,
	}
}
