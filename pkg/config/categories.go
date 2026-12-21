package config

// SettingsCategory describes one tab/section shared by config rendering and the
// interactive settings TUI.
type SettingsCategory struct {
	ID          string
	Label       string
	DisplayName string
	Description string
	Keys        []string
	DisplayKeys []string
}

// EffectiveDisplayKeys returns the ordered keys shown by /config renderers.
func (c SettingsCategory) EffectiveDisplayKeys() []string {
	if len(c.DisplayKeys) > 0 {
		return c.DisplayKeys
	}
	return c.Keys
}

// EffectiveDisplayName returns the heading used by /config renderers.
func (c SettingsCategory) EffectiveDisplayName() string {
	if c.DisplayName != "" {
		return c.DisplayName
	}
	return c.Label
}

// SettingsCategories is the canonical ordered list of config tabs and keys.
var SettingsCategories = []SettingsCategory{
	{
		ID:          "general",
		Label:       "General",
		Description: "Model, reasoning effort, temperature, timeout, and primary context limits",
		Keys: []string{
			"model", "reasoning_effort", "temperature", "show_thinking",
			"timeout", "context_profile", "context_window_limit",
			"max_completion_tokens", "max_reasoning_steps",
		},
		DisplayKeys: []string{
			"endpoint", "model", "active_provider", "providers",
			"reasoning_effort", "temperature", "show_thinking",
			"timeout", "context_profile", "context_window_limit",
			"max_completion_tokens", "max_reasoning_steps",
		},
	},
	{
		ID:          "appearance",
		Label:       "Appearance",
		Description: "Color themes, syntax highlighting, status bar badges, and scroll mode",
		Keys: []string{
			"theme", "syntax_theme", "bash_syntax_color", "markdown_render",
			"collapse_results",
			"prompt_max_lines", "native_scroll", "show_tokens", "show_cost", "currency", "show_workspace",
			"show_session", "show_reasoning_badge", "show_collapse_badge",
			"show_git_branch", "show_sticky_question", "show_auto_badge",
			"hover_tooltips", "show_microseconds",
		},
	},
	{
		ID:          "behavior",
		Label:       "Behavior",
		Description: "Approvals, guided workflow, tool parallelism, safety guards, and loop controls",
		Keys: []string{
			"auto_approve", "guided_mode", "ask_user_mode", "parallel_tool_calls",
			"batch_fail_fast", "stream_writes", "direct_commands", "persistent_bash",
			"file_observation_guard", "strict_syntax", "atomic_writes", "adaptive_steps",
			"tool_exposure",
			"repeat_guard_limit", "repeat_reminder_thresholds",
		},
	},
	{
		ID:          "context",
		Label:       "Context",
		Description: "Dynamic context scaling, history compression, and memory files",
		Keys: []string{
			"auto_adapt_context", "min_context_window", "history_compression",
			"compression_threshold", "context_files", "memory_policy",
			"prompt_cache_breakpoints", "history_page_size", "max_tool_output_bytes",
		},
	},
	{
		ID:          "tools",
		Label:       "Tools & MCP",
		Description: "MCP servers, local plugins, tool restrictions, hooks, prompts, and debug logging",
		Keys: []string{
			"mcp", "local_plugins", "disabled_tools",
			"before_tool_hook", "after_tool_hook", "debug_log_file", "debug_log_payloads",
		},
		DisplayKeys: []string{
			"mcp", "mcp_servers", "local_plugins", "disabled_tools",
			"before_tool_hook", "after_tool_hook",
			"debug_log_file", "debug_log_payloads",
		},
	},
	{
		ID:          "security",
		Label:       "Security",
		DisplayName: "Security & PQC",
		Description: "Post-quantum cryptography (ML-KEM + ML-DSA) and TLS certificates",
		Keys: []string{
			"tls_verify", "ca_file", "cert_file", "key_file",
		},
		DisplayKeys: []string{
			"crypt", "tls_verify", "ca_file", "cert_file", "key_file", "api_key",
		},
	},
}
