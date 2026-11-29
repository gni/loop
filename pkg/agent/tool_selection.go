package agent

import (
	"context"
	"strings"

	"loop/pkg/agent/tool"
)

func (a *Agent) hasSpawnedAgents() bool {
	if a == nil {
		return false
	}
	a.SpawnedAgentsMu.RLock()
	defer a.SpawnedAgentsMu.RUnlock()
	return len(a.SpawnedAgents) > 0
}

func (a *Agent) selectInferenceTools(ctx context.Context, tools []tool.Tool, allowlist []string) []tool.Tool {
	cfg := a.configForRun(ctx)
	if cfg == nil || allowlist != nil {
		return tools
	}
	mode := strings.ToLower(strings.TrimSpace(cfg.ToolExposure))
	if mode == "full" {
		return tools
	}
	discovery := false
	for _, definition := range tools {
		if definition.Function.Name == "search_tools" {
			discovery = true
			break
		}
	}
	if !discovery {
		return tools
	} // Never hide capabilities without a discovery route.

	// Keep the selected tool catalog strictly deterministic across turns and
	// steps so the serialized tool prefix stays KV-cache-aligned. Volatile
	// per-turn state (prompt keywords, active background tasks, task progress)
	// must never add or remove schemas mid-session.
	askUserEnabled := !strings.EqualFold(strings.TrimSpace(cfg.AskUserMode), "disabled")
	subagentsEnabled := cfg.MaxSubagentDepth > 0

	selected := make([]tool.Tool, 0, len(tools))
	for _, definition := range tools {
		name := definition.Function.Name
		needed := a.Registry.IsExposed(name)
		if strings.HasPrefix(name, "mcp__") {
			if owner, ok := a.MCPToolServer(name); ok && cfg.MCPServers[owner].Exposure != "search" {
				needed = true
			}
		}
		if strings.HasPrefix(name, "subagent__") {
			needed = true
		}
		switch name {
		case "read", "edit", "write", "bash", "grep", "find_files", "list_directory", "todo", "search_tools",
			"task_state", "get_task_status", "stop_task", "search_symbols", "web_fetch", "load_skill":
			needed = true
		case "ask_user":
			needed = needed || askUserEnabled
		case "create_subagent", "remove_subagent", "list_subagents", "inspect_subagent":
			needed = needed || subagentsEnabled
		}
		if needed {
			selected = append(selected, definition)
		}
	}
	return selected
}
