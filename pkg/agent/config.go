package agent

import (
	"errors"
	"fmt"
	"net/http"
	"reflect"

	"github.com/gni/loop/pkg/agent/skills"
	"github.com/gni/loop/pkg/agent/tool"
	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/domain/limits"
	transporthttp "github.com/gni/loop/pkg/transport/http"
)

// ConfigApplyError reports a configuration that was committed before a
// dependent service failed. Callers must finish synchronizing active state.
type ConfigApplyError struct{ Err error }

func (e *ConfigApplyError) Error() string { return "configuration applied, but " + e.Err.Error() }
func (e *ConfigApplyError) Unwrap() error { return e.Err }

// ConfigApplied distinguishes committed updates from preparation failures.
func ConfigApplied(err error) bool {
	var applied *ConfigApplyError
	return err == nil || errors.As(err, &applied)
}

// ApplyConfig prepares local resources before replacing the active configuration.
// Callers must keep inference idle while changing configuration.
func (a *Agent) ApplyConfig(input *config.Config) error {
	return a.applyConfig(input, false)
}

// ReloadConfigResources refreshes file-backed resources before committing their
// new configuration. Callers must reserve the owning session's idle guard.
func (a *Agent) ReloadConfigResources(input *config.Config) error {
	return a.applyConfig(input, true)
}

func (a *Agent) applyConfig(input *config.Config, reloadResources bool) error {
	if a == nil || a.Registry == nil {
		return fmt.Errorf("agent is unavailable")
	}
	next, err := config.Clone(input)
	if err != nil {
		return err
	}
	next.UpdateActiveProvider()
	if err := next.ValidateSettings(); err != nil {
		return err
	}
	next.NormalizeSafety()
	next.Limits = limits.Resolve(next.Limits)
	a.LLMProviderMu.RLock()
	previous := a.Config
	prevClient := a.HTTPClient
	a.LLMProviderMu.RUnlock()
	client, err := httpClientForConfig(previous, prevClient, next)
	if err != nil {
		return err
	}
	plugins := tool.NewToolRegistry()
	pluginsChanged := reloadResources || previous == nil || previous.LocalPlugins != next.LocalPlugins || previous.ProjectResources != next.ProjectResources || !reflect.DeepEqual(previous.PluginDirectories, next.PluginDirectories)
	if pluginsChanged && next.LocalPlugins {
		for _, dir := range a.pluginDirsForConfig(next) {
			if err := tool.RegisterPluginsContext(a.Context(), plugins, dir); err != nil {
				return fmt.Errorf("load plugins: %w", err)
			}
		}
	}
	skillsChanged := reloadResources || previous == nil || previous.SkillsDir != next.SkillsDir || previous.ProjectResources != next.ProjectResources || !reflect.DeepEqual(previous.SkillDirectories, next.SkillDirectories)
	var loadedSkills []tool.Skill
	var skillWarnings []string
	if skillsChanged {
		loadedSkills, skillWarnings, err = skills.LoadFromDirsCaptured(a.skillDirsForConfig(next)...)
		if err != nil {
			return fmt.Errorf("load skills: %w", err)
		}
	}
	logger := a.debugLogger()
	loggerChanged := a.GetDebugLogPath() != ResolveDebugTarget(next.DebugLogFile)
	if loggerChanged {
		logger, err = openDebugLoggerWithOptions(next.DebugLogFile, next.DebugLogPayloads)
		if err != nil {
			return fmt.Errorf("open debug log: %w", err)
		}
	}
	committed := false
	defer func() {
		if !committed && loggerChanged && logger != nil {
			logger.Close()
		}
	}()
	mcpChanged := previous == nil || previous.MCP != next.MCP || !config.MCPServersEqual(previous.MCPServers, next.MCPServers) || tlsSettingsChanged(previous, next)
	a.LLMProviderMu.Lock()
	previousClient := a.HTTPClient
	a.HTTPClient = client
	a.Config = next
	a.ensureGuided().SetEnabled(next.GuidedMode)
	if a.FileObservations != nil {
		a.FileObservations.SetDisabled(!next.FileObservationGuard)
	}
	a.syncOpenAIProviderLocked(next, true)
	a.LLMProviderMu.Unlock()
	if ui, ok := a.UI.(interface{ SetConfig(*config.Config) }); ok {
		ui.SetConfig(next)
	}
	if previousClient != nil && previousClient != client {
		previousClient.CloseIdleConnections()
	}
	if pluginsChanged {
		a.Registry.ReplacePrefix("plugin__", plugins.GetAllExecutors())
	}
	if skillsChanged {
		a.SetActiveSkills(loadedSkills)
		a.SetSkillWarnings(skillWarnings)
	}
	if loggerChanged {
		a.stateMu.Lock()
		oldLogger := a.DebugLogger
		a.DebugLogger = logger
		a.stateMu.Unlock()
		if oldLogger != nil {
			oldLogger.Close()
		}
	} else if logger != nil {
		logger.SetIncludePayloads(next.DebugLogPayloads)
	}
	committed = true
	limits.Set(next.Limits)

	a.stateMu.Lock()
	a.emittedMemoryErrors = nil
	a.stateMu.Unlock()
	a.syncToolAvailability()
	a.markSystemPromptDirty()
	if mcpChanged {
		a.StopMCPServers()
		servers := config.CopyMCPServers(next.MCPServers)
		if err := a.StartMCPServers(servers); err != nil {
			return &ConfigApplyError{Err: err}
		}
	}
	return nil
}

func tlsSettingsChanged(previous, next *config.Config) bool {
	return previous == nil ||
		previous.TLSVerify != next.TLSVerify ||
		previous.CAFile != next.CAFile ||
		previous.CertFile != next.CertFile ||
		previous.KeyFile != next.KeyFile ||
		previous.Crypt.Enabled != next.Crypt.Enabled ||
		previous.Crypt.Suite != next.Crypt.Suite ||
		previous.Crypt.StrictTLS != next.Crypt.StrictTLS
}

func httpClientForConfig(previousCfg *config.Config, previous *http.Client, next *config.Config) (*http.Client, error) {
	if previous != nil && !tlsSettingsChanged(previousCfg, next) && next.CAFile == "" && next.CertFile == "" && next.KeyFile == "" && !next.Crypt.Enabled {
		return previous, nil
	}
	tlsConfig, err := config.GetTLSConfig(next)
	if err != nil {
		return nil, err
	}
	if previous == nil {
		previous = &http.Client{}
	}
	return transporthttp.NewClient(transporthttp.ClientOptions{
		Base:                  previous,
		TLSConfig:             tlsConfig,
		MinIdleConnsPerHost:   16,
		RequireTransportClone: tlsSettingsChanged(previousCfg, next),
	})
}
