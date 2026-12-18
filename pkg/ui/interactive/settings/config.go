package settings

import (
	"bytes"
	"fmt"
	"io"
	"strings"

	"github.com/alecthomas/chroma/v3/quick"

	"loop/pkg/config"
	"loop/pkg/domain/limits"
	"loop/pkg/ui/interactive"
	"loop/pkg/ui/style"
)

// ResolveConfigCategory normalizes a category name or alias into one of the
// canonical settings tab IDs (general, appearance, behavior, context, tools, security, limits).
func ResolveConfigCategory(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "general", "core", "model":
		return "general", true
	case "appearance", "ui", "display", "theme", "visual":
		return "appearance", true
	case "behavior", "workflow", "execution":
		return "behavior", true
	case "agents", "agent", "subagents", "subagent":
		return "agents", true
	case "context", "memory", "compression":
		return "context", true
	case "tools", "mcp", "plugins", "hooks", "debug":
		return "tools", true
	case "security", "crypt", "pqc", "tls":
		return "security", true
	case "limits", "limit", "budgets":
		return "limits", true
	default:
		return "", false
	}
}

// ConfigCategoryOrder defines which config keys belong to each category tab in display order.
var configCategoryKeys = []struct {
	id          string
	label       string
	description string
	keys        []string
}{
	{
		id:          "general",
		label:       "General",
		description: "Model, reasoning effort, temperature, timeout, and primary context limits",
		keys: []string{
			"model", "reasoning_effort", "temperature", "show_thinking",
			"timeout", "context_profile", "context_window_limit",
			"max_completion_tokens", "max_reasoning_steps",
		},
	},
	{
		id:          "appearance",
		label:       "Appearance",
		description: "Color themes, syntax highlighting, status bar badges, and scroll mode",
		keys: []string{
			"theme", "syntax_theme", "bash_syntax_color", "markdown_render",
			"collapse_results",
			"prompt_max_lines", "native_scroll", "show_tokens", "show_cost", "currency", "show_workspace",
			"show_session", "show_reasoning_badge", "show_collapse_badge",
			"show_git_branch", "show_sticky_question", "show_auto_badge",
			"hover_tooltips", "show_microseconds",
		},
	},
	{
		id:          "behavior",
		label:       "Behavior",
		description: "Approvals, guided workflow, tool parallelism, safety guards, and loop controls",
		keys: []string{
			"auto_approve", "guided_mode", "ask_user_mode", "parallel_tool_calls",
			"batch_fail_fast", "stream_writes", "direct_commands", "persistent_bash",
			"file_observation_guard", "strict_syntax", "atomic_writes", "adaptive_steps",
			"tool_exposure",
			"repeat_guard_limit", "repeat_reminder_thresholds",
		},
	},
	{
		id:          "context",
		label:       "Context",
		description: "Dynamic context scaling, history compression, and memory files",
		keys: []string{
			"auto_adapt_context", "min_context_window", "history_compression",
			"compression_threshold", "context_files", "memory_policy",
			"prompt_cache_breakpoints", "history_page_size", "max_tool_output_bytes",
		},
	},
	{
		id:          "tools",
		label:       "Tools & MCP",
		description: "MCP servers, local plugins, tool restrictions, hooks, prompts, and debug logging",
		keys: []string{
			"mcp", "local_plugins", "disabled_tools",
			"before_tool_hook", "after_tool_hook", "debug_log_file", "debug_log_payloads",
		},
	},
	{
		id:          "security",
		label:       "Security",
		description: "Post-quantum cryptography (ML-KEM + ML-DSA) and TLS certificates",
		keys: []string{
			"tls_verify", "ca_file", "cert_file", "key_file",
		},
	},
}

func buildAppearancePreview(cloned *config.Config) func(*strings.Builder) {
	return func(buf *strings.Builder) {
		previewTheme := style.ResolveConfiguredTheme(cloned.Theme, cloned.SyntaxTheme)
		borderStyle := style.NewStyle().Foreground(previewTheme.Border)
		labelStyle := style.NewStyle().Foreground(previewTheme.TextMuted)

		synTheme := previewTheme.ChromaStyle
		if synTheme == "" {
			synTheme = "github-dark"
		}

		var codeBuf bytes.Buffer
		sampleCode := `func main() { fmt.Println("Hello, loop!") }`
		if style.IsSyntaxDisabled(synTheme) {
			codeBuf.WriteString(style.NewStyle().Foreground(previewTheme.Text).Render(sampleCode))
		} else if formatter := style.ChromaFormatterName(); formatter != "" {
			_ = quick.Highlight(&codeBuf, sampleCode, "go", formatter, synTheme)
		} else {
			codeBuf.WriteString(sampleCode)
		}
		codeLine := strings.TrimSpace(codeBuf.String())

		buf.WriteString("  " + borderStyle.Render("────────────────────────────────────────────────────────────────────────") + "\n")
		buf.WriteString(fmt.Sprintf("  %s %s %s %s %s %s %s   %s %s\n",
			labelStyle.Render("Palette:"),
			style.NewStyle().Foreground(previewTheme.Primary).Bold(true).Render("Primary"),
			style.NewStyle().Foreground(previewTheme.Secondary).Render("Secondary"),
			style.NewStyle().Foreground(previewTheme.Highlight).Render("Highlight"),
			style.NewStyle().Foreground(previewTheme.Success).Render("Success"),
			style.NewStyle().Foreground(previewTheme.Warning).Render("Warning"),
			style.NewStyle().Foreground(previewTheme.Error).Render("Error"),
			labelStyle.Render("Syntax ("+synTheme+"):"),
			codeLine,
		))
	}
}

func buildConfigCategories(cloned *config.Config) []interactive.SettingCategory {
	allItems := buildConfigSettingItems(cloned)
	byID := make(map[string]*interactive.SettingItem, len(allItems))
	for _, it := range allItems {
		byID[it.ID] = it
	}
	assigned := make(map[string]bool, len(allItems))

	cryptItems := BuildCryptSettingItems(cloned, false)
	resetCrypt := &interactive.SettingItem{
		ID:          "reset_crypt",
		Name:        "reset crypt settings to defaults",
		Category:    "Security",
		Description: "Restore post-quantum suite and TLS strictness defaults (does not delete vault keys)",
		Value:       func() string { return config.FormatCryptSummary(cloned.Crypt) },
		OnAction: func() error {
			cloned.Crypt = config.DefaultCryptConfig()
			return nil
		},
	}

	limitItems := BuildLimitSettingItems(cloned, false)
	for _, it := range limitItems {
		it.Category = "Limits"
	}
	resetLimits := &interactive.SettingItem{
		ID:          "reset_limits",
		Name:        "reset all limits to defaults",
		Category:    "Limits",
		Description: "Restore every operational limit and reasoning token budget to its compiled default",
		Value:       func() string { return config.FormatLimitsSummary(cloned.Limits) },
		OnAction: func() error {
			cloned.Limits = limits.Defaults()
			return nil
		},
	}

	categories := make([]interactive.SettingCategory, 0, len(configCategoryKeys)+1)
	for _, spec := range configCategoryKeys {
		var catItems []*interactive.SettingItem
		if spec.id == "security" {
			for _, it := range cryptItems {
				it.Category = spec.label
				catItems = append(catItems, it)
			}
		}
		for _, k := range spec.keys {
			if it, ok := byID[k]; ok && !assigned[k] {
				it.Category = spec.label
				catItems = append(catItems, it)
				assigned[k] = true
			}
		}
		if spec.id == "security" {
			catItems = append(catItems, resetCrypt)
		}
		itemsSlice := catItems
		var extra func(*strings.Builder)
		if spec.id == "appearance" {
			extra = buildAppearancePreview(cloned)
		}
		categories = append(categories, interactive.SettingCategory{
			ID:          spec.id,
			Label:       spec.label,
			Description: spec.description,
			Items:       func() []*interactive.SettingItem { return itemsSlice },
			ExtraRender: extra,
		})
	}

	// Ensure any future scalar config keys appear under General rather than disappearing.
	var leftovers []*interactive.SettingItem
	for _, it := range allItems {
		if !assigned[it.ID] {
			it.Category = "General"
			leftovers = append(leftovers, it)
		}
	}
	if len(leftovers) > 0 && len(categories) > 0 {
		baseGeneral := categories[0].Items()
		merged := append(append([]*interactive.SettingItem(nil), baseGeneral...), leftovers...)
		categories[0].Items = func() []*interactive.SettingItem { return merged }
	}

	// Agents category tab.
	subagentItems := interactive.BuildSubagentGlobalItems(cloned)
	for _, it := range subagentItems {
		it.Category = "Agents"
	}
	resetSubagents := &interactive.SettingItem{
		ID:          "reset_subagents",
		Name:        "reset subagent orchestration defaults",
		Category:    "Agents",
		Description: "Restore global subagent orchestration defaults (preserves saved profiles)",
		Value:       func() string { return config.FormatSubagentsSummary(cloned.Subagents) },
		OnAction: func() error {
			profiles := config.CopySubagentProfiles(cloned.Subagents.Profiles)
			cloned.Subagents = config.DefaultSubagentsConfig()
			cloned.Subagents.Profiles = profiles
			return nil
		},
	}
	agentsItems := append(subagentItems, resetSubagents)
	categories = append(categories, interactive.SettingCategory{
		ID:          "agents",
		Label:       "Agents",
		Description: "Subagent orchestration mode (sequential Ansible vs parallel), concurrency, token/step budgets (use /agent for profiles)",
		Items:       func() []*interactive.SettingItem { return agentsItems },
	})

	// Limits category tab.
	limitsWithReset := make([]*interactive.SettingItem, 0, len(limitItems)+1)
	limitsWithReset = append(limitsWithReset, resetLimits)
	limitsWithReset = append(limitsWithReset, limitItems...)
	categories = append(categories, interactive.SettingCategory{
		ID:          "limits",
		Label:       "Limits",
		Description: "Operational ceilings for workers, file/search caps, tasks, compaction, MCP timeouts, and reasoning budgets",
		Items:       func() []*interactive.SettingItem { return limitsWithReset },
	})

	return categories
}

// RunCategorizedConfigMenu runs the categorized tabbed settings menu on cloned without
// opening a separate alt-screen lifecycle (useful inside an existing alt-screen or tests).
func RunCategorizedConfigMenu(rlInput io.Reader, rlOutput io.Writer, cloned *config.Config, initialCategory string) error {
	categories := buildConfigCategories(cloned)
	resolveTheme := func() style.UITheme {
		return style.ResolveConfiguredTheme(cloned.Theme, cloned.SyntaxTheme)
	}
	return interactive.RunCategorizedSettingsLoop(rlInput, rlOutput, resolveTheme, "Settings", categories, initialCategory)
}

// RunInteractiveConfigCategory opens the categorized interactive settings UI focused on initialCategory.
func RunInteractiveConfigCategory(cfg *config.Config, theme style.UITheme, rlInput io.Reader, rlOutput io.Writer, initialCategory string) (*config.Config, error) {
	copied, err := config.Clone(cfg)
	if err != nil {
		return nil, err
	}
	cloned := *copied
	before, err := interactive.ConfigSnapshot(&cloned)
	if err != nil {
		return nil, err
	}
	isTTY, err := interactive.WithAltScreenTerminal(rlInput, rlOutput, func() error {
		sr := interactive.NewSessionReader(rlInput)
		defer sr.Close()
		return RunCategorizedConfigMenu(sr, rlOutput, &cloned, initialCategory)
	})
	if !isTTY {
		return nil, fmt.Errorf("settings editor requires an interactive terminal")
	}
	changed, err := interactive.FinalizeConfigModal(before, &cloned, err)
	if err != nil || !changed {
		return nil, err
	}
	cloned.NormalizeSafety()
	cloned.Limits = limits.Resolve(cloned.Limits)
	return &cloned, nil
}

func RunInteractiveConfig(cfg *config.Config, theme style.UITheme, rlInput io.Reader, rlOutput io.Writer) (*config.Config, error) {
	return RunInteractiveConfigCategory(cfg, theme, rlInput, rlOutput, "general")
}

// RunInteractiveLimitsConfig opens the interactive TUI focused directly on the Limits category.
func RunInteractiveLimitsConfig(cfg *config.Config, theme style.UITheme, rlInput io.Reader, rlOutput io.Writer) (*config.Config, error) {
	return RunInteractiveConfigCategory(cfg, theme, rlInput, rlOutput, "limits")
}

// RunLimitsMenu runs the interactive menu loop for editing Config.Limits.
func RunLimitsMenu(rlInput io.Reader, rlOutput io.Writer, theme style.UITheme, cloned *config.Config) error {
	limitItems := BuildLimitSettingItems(cloned, false)
	resetItem := &interactive.SettingItem{
		ID:          "reset_limits",
		Name:        "reset all limits to defaults",
		Description: "Restore every operational limit and reasoning token budget to its compiled default",
		Value:       func() string { return config.FormatLimitsSummary(cloned.Limits) },
		OnAction: func() error {
			cloned.Limits = limits.Defaults()
			return nil
		},
	}
	return interactive.RunSettingsMenuLoop(rlInput, rlOutput, theme, "settings / limits", func() []*interactive.SettingItem {
		result := make([]*interactive.SettingItem, 0, len(limitItems)+1)
		result = append(result, resetItem)
		result = append(result, limitItems...)
		return result
	}, nil)
}

// RunInteractiveCryptConfig opens the interactive TUI focused directly on the Security (PQC) category.
func RunInteractiveCryptConfig(cfg *config.Config, theme style.UITheme, rlInput io.Reader, rlOutput io.Writer) (*config.Config, error) {
	return RunInteractiveConfigCategory(cfg, theme, rlInput, rlOutput, "security")
}

// RunCryptMenu runs the interactive menu loop for editing Config.Crypt.
func RunCryptMenu(rlInput io.Reader, rlOutput io.Writer, theme style.UITheme, cloned *config.Config) error {
	cryptItems := BuildCryptSettingItems(cloned, false)
	resetItem := &interactive.SettingItem{
		ID:          "reset_crypt",
		Name:        "reset crypt settings to defaults",
		Description: "Restore post-quantum suite and TLS strictness defaults (does not delete vault keys)",
		Value:       func() string { return config.FormatCryptSummary(cloned.Crypt) },
		OnAction: func() error {
			cloned.Crypt = config.DefaultCryptConfig()
			return nil
		},
	}
	return interactive.RunSettingsMenuLoop(rlInput, rlOutput, theme, "settings / crypt (PQC)", func() []*interactive.SettingItem {
		result := make([]*interactive.SettingItem, 0, len(cryptItems)+1)
		result = append(result, cryptItems...)
		result = append(result, resetItem)
		return result
	}, nil)
}
