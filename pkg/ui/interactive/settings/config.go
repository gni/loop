package settings

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"

	"github.com/alecthomas/chroma/v3/quick"

	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/domain/limits"
	"github.com/gni/loop/pkg/terminal"
	"github.com/gni/loop/pkg/ui/interactive"
	"github.com/gni/loop/pkg/ui/style"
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

func buildConfigCategories(cloned *config.Config, profileItems func() []*interactive.SettingItem) []interactive.SettingCategory {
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

	categories := make([]interactive.SettingCategory, 0, len(config.SettingsCategories)+1)
	for _, spec := range config.SettingsCategories {
		var catItems []*interactive.SettingItem
		if spec.ID == "security" {
			for _, it := range cryptItems {
				it.Category = spec.Label
				catItems = append(catItems, it)
			}
		}
		for _, k := range spec.Keys {
			if it, ok := byID[k]; ok && !assigned[k] {
				it.Category = spec.Label
				catItems = append(catItems, it)
				assigned[k] = true
			}
		}
		if spec.ID == "security" {
			catItems = append(catItems, resetCrypt)
		}
		itemsSlice := catItems
		var extra func(*strings.Builder)
		if spec.ID == "appearance" {
			extra = buildAppearancePreview(cloned)
		}
		categories = append(categories, interactive.SettingCategory{
			ID:          spec.ID,
			Label:       spec.Label,
			Description: spec.Description,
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

	// Agents category tab: switch active profile, add/edit/delete profiles, and tune global orchestration.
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
			active := cloned.Subagents.ActiveProfile
			cloned.Subagents = config.DefaultSubagentsConfig()
			cloned.Subagents.Profiles = profiles
			cloned.Subagents.ActiveProfile = active
			return nil
		},
	}
	baseAgentsItems := append(subagentItems, resetSubagents)
	categories = append(categories, interactive.SettingCategory{
		ID:          "agents",
		Label:       "Agents",
		Description: "Switch active agent profile, add/edit/delete profiles, and tune sequential/parallel orchestration",
		Items: func() []*interactive.SettingItem {
			if profileItems == nil {
				return baseAgentsItems
			}
			extra := profileItems()
			out := make([]*interactive.SettingItem, 0, len(extra)+len(baseAgentsItems))
			for _, it := range extra {
				it.Category = "Agents"
				out = append(out, it)
			}
			return append(out, baseAgentsItems...)
		},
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
	resolveTheme := func() style.UITheme {
		return style.ResolveConfiguredTheme(cloned.Theme, cloned.SyntaxTheme)
	}
	sr, ok := rlInput.(*interactive.SessionReader)
	if !ok {
		sr = interactive.NewSessionReader(rlInput)
		defer sr.Close()
	}
	sigChan := make(chan os.Signal, 1)
	terminal.NotifyResize(sigChan)
	defer signal.Stop(sigChan)
	profileItems := func() []*interactive.SettingItem {
		return interactive.BuildSubagentProfileItems(cloned, nil, sr, sigChan, rlOutput, resolveTheme())
	}
	categories := buildConfigCategories(cloned, profileItems)
	return interactive.RunCategorizedSettingsLoop(sr, rlOutput, resolveTheme, "Settings", categories, initialCategory)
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
