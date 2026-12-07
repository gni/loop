package render

import (
	"fmt"
	"io"
	"strings"

	"loop/pkg/config"
	"loop/pkg/ui/render/markdown"
	"loop/pkg/ui/style"
)

type configKVPair struct {
	key string
	val string
}

func renderConfigBox(w io.Writer, title, tip string, pairs []configKVPair, keyColWidth int, theme style.UITheme) {
	termW := markdown.RenderWidth(w)

	borderStyle := style.NewStyle().
		Border(style.RoundedBorder()).
		BorderForeground(theme.Border).
		Padding(1, 2).
		Margin(0, 0).
		MaxWidth(termW)

	titleStyle := style.NewStyle().
		Foreground(theme.Primary).
		Bold(true)

	keyStyle := style.NewStyle().
		Foreground(theme.Secondary)

	formatCell := func(p configKVPair) string {
		kPad := max(keyColWidth-style.CellWidth(p.key), 1)
		return fmt.Sprintf("%s%s%s", keyStyle.Render(p.key), strings.Repeat(" ", kPad), p.val)
	}

	var rowsBuilder strings.Builder
	if termW >= 140 {
		rows := (len(pairs) + 1) / 2
		colWidth := max((termW-10)/2, 34)
		sep := style.NewStyle().Foreground(theme.Border).Render(" │ ")

		for r := range rows {
			left := formatCell(pairs[r])
			if r+rows < len(pairs) {
				right := formatCell(pairs[r+rows])
				leftVis := style.CellWidth(left)
				pad := ""
				if leftVis < colWidth {
					pad = strings.Repeat(" ", colWidth-leftVis)
				}
				rowsBuilder.WriteString(fmt.Sprintf("  %s%s%s%s\n", left, pad, sep, right))
			} else {
				rowsBuilder.WriteString(fmt.Sprintf("  %s\n", left))
			}
		}
	} else {
		for _, p := range pairs {
			rowsBuilder.WriteString(fmt.Sprintf("  %s\n", formatCell(p)))
		}
	}

	configStr := fmt.Sprintf(
		"%s\n\n%s\n%s",
		titleStyle.Render(title),
		rowsBuilder.String(),
		tip,
	)

	fmt.Fprintln(w, borderStyle.Render(configStr))
}

type configDisplaySection struct {
	id    string
	title string
	keys  []string
}

var configDisplaySections = []configDisplaySection{
	{
		id:    "general",
		title: "General",
		keys: []string{
			"endpoint", "model", "active_provider", "providers",
			"reasoning_effort", "temperature", "show_thinking",
			"timeout", "context_profile", "context_window_limit",
			"max_completion_tokens", "max_reasoning_steps",
		},
	},
	{
		id:    "appearance",
		title: "Appearance",
		keys: []string{
			"theme", "syntax_theme", "bash_syntax_color", "markdown_render",
			"collapse_results", "logo", "reduced_motion", "logo_brightness",
			"prompt_max_lines", "native_scroll", "show_tokens", "show_workspace",
			"show_session", "show_reasoning_badge", "show_collapse_badge",
			"show_git_branch", "show_sticky_question", "show_auto_badge",
			"hover_tooltips", "show_microseconds",
		},
	},
	{
		id:    "behavior",
		title: "Behavior",
		keys: []string{
			"auto_approve", "guided_mode", "ask_user_mode", "parallel_tool_calls",
			"batch_fail_fast", "stream_writes", "direct_commands", "persistent_bash",
			"file_observation_guard", "strict_syntax", "atomic_writes", "adaptive_steps",
			"shell_scan_defaults", "tool_exposure", "recap", "recap_interval",
			"repeat_guard_limit", "repeat_reminder_thresholds",
		},
	},
	{
		id:    "context",
		title: "Context & Subagents",
		keys: []string{
			"auto_adapt_context", "min_context_window", "history_compression",
			"compression_threshold", "compact_prompt", "context_files", "memory_policy",
			"prompt_cache_breakpoints", "history_page_size", "max_tool_output_bytes",
			"max_subagent_depth", "subagent_timeout", "subagent_token_budget",
		},
	},
	{
		id:    "tools",
		title: "Tools & MCP",
		keys: []string{
			"mcp", "mcp_servers", "local_plugins", "disabled_tools",
			"prompts_file", "before_tool_hook", "after_tool_hook",
			"debug_log_file", "debug_log_payloads",
		},
	},
	{
		id:    "security",
		title: "Security & PQC",
		keys: []string{
			"crypt", "tls_verify", "ca_file", "cert_file", "key_file", "api_key",
		},
	},
	{
		id:    "limits",
		title: "Limits",
		keys:  []string{"limits"},
	},
}

func formatConfigDisplayPair(cfg *config.Config, key string, termW int, valStyle style.Style) configKVPair {
	value, _ := cfg.SettingValue(key)
	if key == "providers" {
		value = fmt.Sprintf("%d configured", len(cfg.Providers))
	}
	if key == "mcp_servers" {
		value = fmt.Sprintf("%d configured", len(cfg.MCPServers))
	}
	if key == "limits" {
		value = config.FormatLimitsSummary(cfg.Limits)
	}
	if key == "crypt" {
		value = config.FormatCryptSummary(cfg.Crypt)
	}
	if key == "api_key" && value != "" {
		value = "<set>"
	}
	value = strings.Join(strings.Fields(SanitizeTerminalText(value)), " ")
	valueWidth := max(1, termW-38)
	if termW >= 140 {
		valueWidth = max(1, (termW-10)/2-30)
	}
	value = style.TruncateCells(value, valueWidth)
	return configKVPair{key + ":", valStyle.Render(value)}
}

func RenderConfig(w io.Writer, cfg *config.Config, theme style.UITheme) {
	termW := markdown.RenderWidth(w)
	valStyle := style.NewStyle().Foreground(theme.Text)
	secStyle := style.NewStyle().Foreground(theme.Primary).Bold(true)
	keyStyle := style.NewStyle().Foreground(theme.Secondary)
	borderStyle := style.NewStyle().
		Border(style.RoundedBorder()).
		BorderForeground(theme.Border).
		Padding(1, 2).
		Margin(0, 0).
		MaxWidth(termW)

	known := make(map[string]bool)
	for _, k := range config.SettingKeys() {
		known[k] = true
	}
	rendered := make(map[string]bool, len(known))
	const keyColWidth = 28

	formatCell := func(p configKVPair) string {
		kPad := max(keyColWidth-style.CellWidth(p.key), 1)
		return fmt.Sprintf("%s%s%s", keyStyle.Render(p.key), strings.Repeat(" ", kPad), p.val)
	}

	writePairs := func(sb *strings.Builder, pairs []configKVPair) {
		if termW >= 140 && len(pairs) > 1 {
			rows := (len(pairs) + 1) / 2
			colWidth := max((termW-10)/2, 34)
			sep := style.NewStyle().Foreground(theme.Border).Render(" │ ")
			for r := range rows {
				left := formatCell(pairs[r])
				if r+rows < len(pairs) {
					right := formatCell(pairs[r+rows])
					leftVis := style.CellWidth(left)
					pad := ""
					if leftVis < colWidth {
						pad = strings.Repeat(" ", colWidth-leftVis)
					}
					sb.WriteString(fmt.Sprintf("  %s%s%s%s\n", left, pad, sep, right))
				} else {
					sb.WriteString(fmt.Sprintf("  %s\n", left))
				}
			}
			return
		}
		for _, p := range pairs {
			sb.WriteString(fmt.Sprintf("  %s\n", formatCell(p)))
		}
	}

	var body strings.Builder
	for i, sec := range configDisplaySections {
		var pairs []configKVPair
		for _, key := range sec.keys {
			if !known[key] || rendered[key] {
				continue
			}
			rendered[key] = true
			pairs = append(pairs, formatConfigDisplayPair(cfg, key, termW, valStyle))
		}
		if len(pairs) == 0 {
			continue
		}
		if i > 0 {
			body.WriteByte('\n')
		}
		body.WriteString(secStyle.Render(sec.title) + "\n")
		writePairs(&body, pairs)
	}

	var other []configKVPair
	for _, key := range config.SettingKeys() {
		if rendered[key] {
			continue
		}
		other = append(other, formatConfigDisplayPair(cfg, key, termW, valStyle))
	}
	if len(other) > 0 {
		body.WriteString("\n" + secStyle.Render("Other") + "\n")
		writePairs(&body, other)
	}

	content := fmt.Sprintf(
		"%s\n\n%s\n%s",
		secStyle.Render("loop runtime settings"),
		body.String(),
		"tip: open categorized TUI with /config [general|appearance|behavior|context|tools|security|limits], or /config show <category>",
	)
	fmt.Fprintln(w, borderStyle.Render(content))
}

// RenderConfigCategory renders a single named category for "/config show <category>".
func RenderConfigCategory(w io.Writer, cfg *config.Config, category string, theme style.UITheme) bool {
	cat := strings.ToLower(strings.TrimSpace(category))
	switch cat {
	case "limits", "limit", "budgets":
		RenderConfigLimits(w, cfg, theme)
		return true
	case "crypt", "pqc":
		RenderConfigCrypt(w, cfg, theme)
		return true
	}
	if cat == "security" || cat == "tls" {
		RenderConfigCrypt(w, cfg, theme)
		return true
	}
	termW := markdown.RenderWidth(w)
	valStyle := style.NewStyle().Foreground(theme.Text)
	for _, sec := range configDisplaySections {
		if sec.id == cat {
			pairs := make([]configKVPair, 0, len(sec.keys))
			for _, key := range sec.keys {
				pairs = append(pairs, formatConfigDisplayPair(cfg, key, termW, valStyle))
			}
			renderConfigBox(
				w,
				"loop settings / "+strings.ToLower(sec.title),
				fmt.Sprintf("tip: edit interactively via /config %s or /config set <key> <value>", sec.id),
				pairs,
				29,
				theme,
			)
			return true
		}
	}
	return false
}

func RenderConfigLimits(w io.Writer, cfg *config.Config, theme style.UITheme) {
	valStyle := style.NewStyle().Foreground(theme.Text)
	specs := config.LimitSettingSpecs()
	pairs := make([]configKVPair, 0, len(specs))
	for _, spec := range specs {
		value, _ := cfg.LimitSettingValue(spec.Key)
		pairs = append(pairs, configKVPair{spec.Key + ":", valStyle.Render(SanitizeTerminalText(value))})
	}
	renderConfigBox(
		w,
		"loop operational limits",
		"tip: edit via /config limits (TUI) or /config set limits.<field> <value> (0 resets to default)",
		pairs,
		38,
		theme,
	)
}

func RenderConfigCrypt(w io.Writer, cfg *config.Config, theme style.UITheme) {
	valStyle := style.NewStyle().Foreground(theme.Text)
	specs := config.CryptSettingSpecs()
	pairs := make([]configKVPair, 0, len(specs))
	for _, spec := range specs {
		value, _ := cfg.CryptSettingValue(spec.Key)
		pairs = append(pairs, configKVPair{spec.Key + ":", valStyle.Render(SanitizeTerminalText(value))})
	}
	renderConfigBox(
		w,
		"loop post-quantum crypt settings",
		"tip: edit via /config crypt (TUI), /config set crypt.<field> <value>, or run /crypt status",
		pairs,
		29,
		theme,
	)
}
