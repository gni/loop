package agent

import (
	"fmt"
	"reflect"
	"slices"

	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/domain/limits"
)

// ConfigurationController coordinates changes with the session that owns execution.
type ConfigurationController interface {
	UpdateConfig(*config.Config) error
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
	config.UIConfig
	GuidedMode        bool
	AutoApprove       bool
	ParallelToolCalls bool
	BatchFailFast     bool
	ReasoningEffort   string
	Model             string
	AskUserMode       string
}

func defaultLiveSettings() LiveSettingsSnapshot {
	return LiveSettingsSnapshot{
		UIConfig: config.UIConfig{
			StreamWrites:       true,
			ShowWorkspace:      true,
			ShowSession:        true,
			ShowReasoningBadge: true,
			ShowCollapseBadge:  true,
			ShowGitBranch:      true,
			ShowStickyQuestion: true,
			ShowAutoBadge:      true,
			HoverTooltips:      true,
			BashSyntaxColor:    true,
		},
	}
}

// LiveSettings returns a synchronized snapshot of live settings, safe for
// concurrent readers and nil agents or configurations.
func (a *Agent) LiveSettings() LiveSettingsSnapshot {
	if a == nil {
		return defaultLiveSettings()
	}
	a.LLMProviderMu.RLock()
	defer a.LLMProviderMu.RUnlock()
	if a.Config == nil {
		return defaultLiveSettings()
	}
	cfg := a.Config
	uiCfg := cfg.UIConfig
	uiCfg.Currency = config.NormalizeCurrency(uiCfg.Currency)
	return LiveSettingsSnapshot{
		UIConfig:          uiCfg,
		GuidedMode:        cfg.GuidedMode,
		AutoApprove:       cfg.AutoApprove,
		ParallelToolCalls: cfg.ParallelToolCalls,
		BatchFailFast:     cfg.BatchFailFast,
		ReasoningEffort:   cfg.ReasoningEffort,
		Model:             cfg.Model,
		AskUserMode:       cfg.AskUserMode,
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

	// UI & display settings (NativeScroll stays structural because it switches terminal mode).
	nativeScroll := cur.NativeScroll
	cur.UIConfig = normalizedNext.UIConfig
	cur.NativeScroll = nativeScroll
	cur.Currency = config.NormalizeCurrency(cur.Currency)

	// Safe scalar inference settings (provider/endpoint/model/APIKey/capabilities stay structural).
	cur.ReasoningEffort = normalizedNext.ReasoningEffort
	cur.Temperature = normalizedNext.Temperature
	cur.FrequencyPenalty = normalizedNext.FrequencyPenalty
	cur.PresencePenalty = normalizedNext.PresencePenalty
	cur.MaxCompletionTokens = normalizedNext.MaxCompletionTokens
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

	// Context, compression, and step settings.
	cur.ContextConfig = normalizedNext.ContextConfig

	// Behavior, execution guards, and memory settings (hooks & disabled_tools stay structural).
	beforeHook, afterHook, disabledTools := cur.BeforeToolHook, cur.AfterToolHook, cur.DisabledTools
	cur.SafetyConfig = normalizedNext.SafetyConfig
	cur.BeforeToolHook, cur.AfterToolHook, cur.DisabledTools = beforeHook, afterHook, disabledTools
	cur.RepeatReminderThresholds = slices.Clone(normalizedNext.RepeatReminderThresholds)
	cur.ContextFiles = normalizedNext.ContextFiles
	cur.MemoryPolicy = normalizedNext.MemoryPolicy
	cur.DebugLogPayloads = normalizedNext.DebugLogPayloads
	cur.Nostop = normalizedNext.Nostop
	cur.Subagents = normalizedNext.Subagents
	cur.Subagents.Profiles = config.CopySubagentProfiles(normalizedNext.Subagents.Profiles)
	cur.Subagents.Normalize()
	cur.ModelPricing = config.CopyModelPricing(normalizedNext.ModelPricing)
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
	toolExposure           string
	contextFiles           bool
	memoryPolicy           string
	contextProfile         string
	contextWindowLimit     int
	autoAdaptContext       bool
	minContextWindow       int
	askUserMode            string
	persistentBash         bool
	strictSyntax           bool
	subagentsEnabled       bool
	subagentsActiveProfile string
	subagentsMode          string
	subagentsMaxParallel   int
	subagentsMaxDepth      int
	subagentsProfiles      int
}

func livePromptState(cfg *config.Config) promptAffectingLiveState {
	if cfg == nil {
		return promptAffectingLiveState{}
	}
	return promptAffectingLiveState{
		toolExposure:           cfg.ToolExposure,
		contextFiles:           cfg.ContextFiles,
		memoryPolicy:           cfg.MemoryPolicy,
		contextProfile:         cfg.ContextProfile,
		contextWindowLimit:     cfg.ContextWindowLimit,
		autoAdaptContext:       cfg.AutoAdaptContext,
		minContextWindow:       cfg.MinContextWindow,
		askUserMode:            cfg.AskUserMode,
		persistentBash:         cfg.PersistentBash,
		strictSyntax:           cfg.StrictSyntax,
		subagentsEnabled:       cfg.Subagents.Enabled,
		subagentsActiveProfile: cfg.Subagents.ActiveProfile,
		subagentsMode:          cfg.Subagents.ExecutionMode,
		subagentsMaxParallel:   cfg.Subagents.MaxParallel,
		subagentsMaxDepth:      cfg.Subagents.MaxDepth,
		subagentsProfiles:      len(cfg.Subagents.Profiles),
	}
}
