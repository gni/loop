package agent

import (
	"slices"
	"strings"

	"github.com/gni/loop/pkg/config"
	domaintool "github.com/gni/loop/pkg/domain/tool"
)

type toolAvailabilitySnapshot struct {
	hasConfig     bool
	disabledTools []string
	askUserMode   string
	mcpEnabled    bool
	localPlugins  bool
	mcpServers    map[string]config.MCPServerConfig
}

func (a *Agent) snapshotToolAvailability() toolAvailabilitySnapshot {
	a.LLMProviderMu.RLock()
	defer a.LLMProviderMu.RUnlock()
	if a.Config == nil {
		return toolAvailabilitySnapshot{}
	}
	return toolAvailabilitySnapshot{
		hasConfig:     true,
		disabledTools: slices.Clone(a.Config.DisabledTools),
		askUserMode:   a.Config.AskUserMode,
		mcpEnabled:    a.Config.MCP,
		localPlugins:  a.Config.LocalPlugins,
		mcpServers:    config.CopyMCPServers(a.Config.MCPServers),
	}
}

func (a *Agent) updateToolConfig(mutate func(cfg *config.Config) bool) (updated bool, hasConfig bool, enableServers map[string]config.MCPServerConfig) {
	a.LLMProviderMu.Lock()
	defer a.LLMProviderMu.Unlock()
	if a.Config == nil {
		return false, false, nil
	}
	next, err := config.Clone(a.Config)
	if err != nil {
		a.DebugLogError("", "clone config for tool settings", err)
		return false, true, nil
	}
	wasMCPDisabled := !next.MCP
	if !mutate(next) {
		return false, true, nil
	}
	a.Config = next
	if wasMCPDisabled && next.MCP {
		enableServers = config.CopyMCPServers(next.MCPServers)
	}
	return true, true, enableServers
}

// syncToolAvailability keeps explicit permissions separate from disabled-by-feature
// tools. Registry state is a derived view, never a source for DisabledTools.
func (a *Agent) syncToolAvailability() {
	if a == nil || a.Registry == nil {
		return
	}
	snap := a.snapshotToolAvailability()
	a.Registry.EnableAll()
	if !snap.hasConfig {
		return
	}
	a.Registry.Disable(snap.disabledTools...)
	if snap.askUserMode == "disabled" {
		a.Registry.Disable("ask_user")
	}
	a.enforceOptionalToolsFor(snap)
}

func containsDisabledTool(names []string, name string) bool {
	for _, current := range names {
		if domaintool.NormalizeName(current) == name {
			return true
		}
	}
	return false
}

func (a *Agent) DisableTools(names ...string) {
	if a == nil || a.Registry == nil {
		return
	}
	updated, hasConfig, _ := a.updateToolConfig(func(cfg *config.Config) bool {
		changed := false
		for _, name := range names {
			normalized := domaintool.NormalizeName(name)
			if normalized == "" {
				continue
			}
			if normalized == "ask_user" {
				if cfg.AskUserMode != "disabled" {
					cfg.SetAskUserMode("disabled")
					changed = true
				}
				continue
			}
			if !containsDisabledTool(cfg.DisabledTools, normalized) {
				cfg.DisabledTools = append(cfg.DisabledTools, normalized)
				changed = true
			}
		}
		return changed
	})
	if !hasConfig {
		a.Registry.Disable(names...)
		a.markSystemPromptDirty()
		return
	}
	if updated {
		a.syncToolAvailability()
		a.markSystemPromptDirty()
	}
}

func (a *Agent) EnableTools(names ...string) {
	if a == nil || a.Registry == nil {
		return
	}
	_, hasConfig, enableServers := a.updateToolConfig(func(cfg *config.Config) bool {
		wasMCPDisabled := !cfg.MCP
		requested := make(map[string]bool, len(names))
		for _, name := range names {
			normalized := domaintool.NormalizeName(name)
			if normalized == "" {
				continue
			}
			requested[normalized] = true
			if normalized == "ask_user" && cfg.AskUserMode == "disabled" {
				cfg.SetAskUserMode("interactive")
			}
			if normalized == "load_mcp" || normalized == "list_mcp_resources" || normalized == "list_mcp_resource_templates" || normalized == "read_mcp_resource" || strings.HasPrefix(normalized, "mcp__") {
				cfg.MCP = true
			}
		}
		// Turning on a feature through a single tool must not silently enable all
		// related tools. Those other tools remain individually opt-in.
		if wasMCPDisabled && cfg.MCP {
			for _, name := range []string{"load_mcp", "list_mcp_resources", "list_mcp_resource_templates", "read_mcp_resource"} {
				if !requested[name] && !containsDisabledTool(cfg.DisabledTools, name) {
					cfg.DisabledTools = append(cfg.DisabledTools, name)
				}
			}
		}
		filtered := cfg.DisabledTools[:0]
		for _, name := range cfg.DisabledTools {
			if !requested[domaintool.NormalizeName(name)] {
				filtered = append(filtered, name)
			}
		}
		cfg.DisabledTools = filtered
		return true
	})
	if !hasConfig {
		a.Registry.Enable(names...)
		a.markSystemPromptDirty()
		return
	}
	if enableServers != nil {
		a.enableMCPDeferred(enableServers)
	}
	a.syncToolAvailability()
	a.markSystemPromptDirty()
}

// enableMCPDeferred makes configured servers discoverable when MCP is enabled
// during an existing session, without blocking the tools menu on connections.
func (a *Agent) enableMCPDeferred(servers map[string]config.MCPServerConfig) {
	a.MCPClientsMu.Lock()
	if a.mcpPending == nil {
		a.mcpPending = make(map[string]config.MCPServerConfig)
	}
	for name, server := range servers {
		if server.Enabled && a.MCPClients[name] == nil {
			a.mcpPending[name] = server
		}
	}
	a.MCPClientsMu.Unlock()
	a.registerResourceTools()
}

func (a *Agent) EnableAllTools() {
	if a == nil || a.Registry == nil {
		return
	}
	_, hasConfig, enableServers := a.updateToolConfig(func(cfg *config.Config) bool {
		cfg.DisabledTools = nil
		if cfg.AskUserMode == "disabled" {
			cfg.SetAskUserMode("interactive")
		}
		cfg.MCP = true
		return true
	})
	if !hasConfig {
		a.Registry.EnableAll()
		a.markSystemPromptDirty()
		return
	}
	if enableServers != nil {
		a.enableMCPDeferred(enableServers)
	}
	a.syncToolAvailability()
	a.markSystemPromptDirty()
}

func (a *Agent) IsToolDisabled(name string) bool {
	if a == nil || a.Registry == nil {
		return false
	}
	return a.Registry.IsDisabled(name)
}

func (a *Agent) GetDisabledTools() []string {
	if a == nil || a.Registry == nil {
		return nil
	}
	return a.Registry.GetDisabledTools()
}

// enforceOptionalToolsFor enforces opt-in even after enable-all and config reloads.
func (a *Agent) enforceOptionalToolsFor(snap toolAvailabilitySnapshot) {
	if a == nil || a.Registry == nil || !snap.hasConfig {
		return
	}
	if !snap.mcpEnabled {
		a.Registry.Disable("load_mcp", "list_mcp_resources", "list_mcp_resource_templates", "read_mcp_resource")
		for name := range a.Registry.GetAllExecutors() {
			if strings.HasPrefix(name, "mcp__") {
				a.Registry.Disable(name)
			}
		}
	}
	for name := range a.Registry.GetAllExecutors() {
		if !snap.localPlugins && strings.HasPrefix(name, "plugin__") {
			a.Registry.Disable(name)
		}
		if strings.HasPrefix(name, "mcp__") {
			if owner, found := a.MCPToolServer(name); found {
				server, ok := snap.mcpServers[owner]
				if !ok || !server.Enabled {
					a.Registry.Disable(name)
				}
			}
		}
	}
}
