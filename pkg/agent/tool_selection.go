package agent

import (
	"context"
	"slices"
	"strings"

	"github.com/gni/loop/pkg/agent/run"
	"github.com/gni/loop/pkg/agent/tool"
	"github.com/gni/loop/pkg/config"
	domaintool "github.com/gni/loop/pkg/domain/tool"
)

func (a *Agent) exposeDiscoveredTools(ctx context.Context, names ...string) {
	if a == nil || a.Registry == nil {
		return
	}
	changed := false
	for _, name := range names {
		if _, ok := a.Registry.Lookup(name); !ok || a.Registry.IsDisabled(name) || a.Registry.IsHidden(name) {
			continue
		}
		if a.Registry.Expose(name) {
			changed = true
		}
		run.NoteDiscoveredTool(ctx, name)
	}
	if changed {
		a.markSystemPromptDirty()
	}
}

func (a *Agent) hasModelSkills() bool {
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	return slices.ContainsFunc(a.ActiveSkills, func(s tool.Skill) bool { return !s.DisableModelInvocation })
}

func (a *Agent) hasEnabledMCPServers(cfg *config.Config) bool {
	if cfg == nil || !cfg.MCP {
		return false
	}
	for _, srv := range cfg.MCPServers {
		if srv.Enabled {
			return true
		}
	}
	return false
}

// toolUnavailableInContext reports tools that cannot perform useful work in the
// current configuration/session state and should never consume schema tokens.
func (a *Agent) toolUnavailableInContext(cfg *config.Config, name string) bool {
	switch name {
	case "load_mcp":
		return len(a.DeferredMCPServers()) == 0
	case "load_skill":
		return !a.hasModelSkills()
	case "ask_user":
		if cfg == nil {
			return a.Inquirer == nil && a.UI == nil
		}
		mode := strings.ToLower(strings.TrimSpace(cfg.AskUserMode))
		return mode == "disabled" || (a.Inquirer == nil && a.UI == nil && mode != "auto_recommended")
	case "list_mcp_resources", "list_mcp_resource_templates", "read_mcp_resource":
		return !a.hasEnabledMCPServers(cfg)
	case "subagent", "inspect_subagent":
		return !a.SubagentsAvailable()
	}
	return false
}

// Select executors before building schemas. The prompt, token estimates and
// model requests must agree on which tools are in the current catalog.
func (a *Agent) inferenceExecutors(ctx context.Context, allowlist []string) []tool.ToolExecutor {
	if a == nil || a.Registry == nil || (allowlist != nil && len(allowlist) == 0) {
		return nil
	}
	tools := a.Registry.GetAvailableExecutors(allowlist)
	cfg := a.configForRun(ctx)
	if cfg == nil || allowlist != nil {
		return tools
	}
	if prof, ok := cfg.ActiveAgentProfile(); ok {
		tools = filterToolsForActiveProfile(tools, prof)
	}

	full := strings.EqualFold(strings.TrimSpace(cfg.ToolExposure), "full")
	hasSearch := slices.ContainsFunc(tools, func(t tool.ToolExecutor) bool { return t.Name() == "search_tools" })
	hasHiddenSearchable := false
	for _, ex := range a.Registry.GetSearchableExecutors(allowlist) {
		n := ex.Name()
		if n == "search_tools" || a.toolUnavailableInContext(cfg, n) {
			continue
		}
		if a.Registry.IsHidden(n) {
			hasHiddenSearchable = true
			break
		}
	}

	if full || !hasSearch {
		return slices.DeleteFunc(tools, func(t tool.ToolExecutor) bool {
			name := t.Name()
			if name == "search_tools" {
				return !hasHiddenSearchable
			}
			return a.toolUnavailableInContext(cfg, name)
		})
	}

	discoverable := hasHiddenSearchable

	// Keep the initial set minimal and cache-stable: 7 core file/shell tools
	// (+ ask_user when interactive). Specialized tools appear only when needed
	// or when explicitly discovered via search_tools.
	filtered := slices.DeleteFunc(tools, func(t tool.ToolExecutor) bool {
		name := t.Name()
		if name == "search_tools" {
			return false // Decided after knowing if any discoverable tool remains hidden.
		}
		if a.toolUnavailableInContext(cfg, name) {
			return true
		}
		switch name {
		case "read", "edit", "write", "bash", "grep", "find_files", "list_directory":
			return false
		}
		if a.Registry.IsExposed(name) || run.ToolDiscovered(ctx, name) {
			return false
		}
		if strings.HasPrefix(name, "mcp__") {
			owner, ok := a.MCPToolServer(name)
			if !ok {
				return true
			}
			if cfg.MCPServers[owner].Exposure == "search" {
				discoverable = true
				return true
			}
			return false
		}
		switch name {
		case "ask_user", "load_skill", "load_mcp", "subagent":
			return false
		case "todo":
			return !a.IsGuidedMode()
		case "get_task_status", "stop_task", "inspect_subagent":
			return true // Auto-exposed when a background task or subagent runs.
		case "list_mcp_resources", "list_mcp_resource_templates", "read_mcp_resource":
			discoverable = true
			return true
		}
		// Plugins and any other optional tools stay discoverable via search_tools.
		discoverable = true
		return true
	})

	if !discoverable {
		filtered = slices.DeleteFunc(filtered, func(t tool.ToolExecutor) bool {
			return t.Name() == "search_tools"
		})
	}
	return filtered
}

func filterToolsForActiveProfile(tools []tool.ToolExecutor, prof config.SubagentProfile) []tool.ToolExecutor {
	explicit := len(prof.Tools) > 0
	if !explicit && !prof.ReadOnly && (prof.TaskKind == "" || prof.TaskKind == "code") {
		return tools
	}
	allowed := make(map[string]bool)
	if explicit {
		for _, name := range prof.Tools {
			if norm := domaintool.NormalizeName(name); norm != "" {
				allowed[norm] = true
			}
		}
	} else {
		for _, name := range config.ToolsForTaskKind(prof.TaskKind, prof.ReadOnly) {
			allowed[domaintool.NormalizeName(name)] = true
		}
		// Keep interactive coordination tools on the main agent unless explicitly restricted.
		for _, name := range []string{"ask_user", "todo", "subagent", "inspect_subagent"} {
			allowed[name] = true
		}
	}
	if prof.ReadOnly {
		for name := range allowed {
			if !tool.IsWorkspaceReadOnly(name) && name != "ask_user" && name != "todo" && name != "subagent" {
				delete(allowed, name)
			}
		}
	}
	return slices.DeleteFunc(tools, func(t tool.ToolExecutor) bool {
		return !allowed[domaintool.NormalizeName(t.Name())]
	})
}
