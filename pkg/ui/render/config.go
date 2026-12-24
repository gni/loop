package render

import (
	"fmt"
	"io"
	"strings"

	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/ui/render/markdown"
	"github.com/gni/loop/pkg/ui/style"
)

type configKVPair struct {
	key string
	val string
}

func writeConfigPairs(sb *strings.Builder, pairs []configKVPair, termW, keyColWidth int, keyStyle, sepStyle style.Style) {
	formatCell := func(p configKVPair) string {
		kPad := max(keyColWidth-style.CellWidth(p.key), 1)
		return fmt.Sprintf("%s%s%s", keyStyle.Render(p.key), strings.Repeat(" ", kPad), p.val)
	}
	if termW >= 140 && len(pairs) > 1 {
		rows := (len(pairs) + 1) / 2
		colWidth := max((termW-10)/2, 34)
		sep := sepStyle.Render(" │ ")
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

func roundedBoxStyle(termW int, theme style.UITheme) style.Style {
	return style.NewStyle().
		Border(style.RoundedBorder()).
		BorderForeground(theme.Border).
		Padding(1, 2).
		Margin(0, 0).
		MaxWidth(termW)
}

func singleLineSanitized(text string) string {
	return strings.Join(strings.Fields(SanitizeTerminalText(text)), " ")
}

func renderConfigBox(w io.Writer, title, tip string, pairs []configKVPair, keyColWidth int, theme style.UITheme) {
	termW := markdown.RenderWidth(w)
	borderStyle := roundedBoxStyle(termW, theme)
	titleStyle := style.NewStyle().Foreground(theme.Primary).Bold(true)
	keyStyle := style.NewStyle().Foreground(theme.Secondary)
	sepStyle := style.NewStyle().Foreground(theme.Border)

	var rowsBuilder strings.Builder
	writeConfigPairs(&rowsBuilder, pairs, termW, keyColWidth, keyStyle, sepStyle)

	configStr := fmt.Sprintf("%s\n\n%s\n%s", titleStyle.Render(title), rowsBuilder.String(), tip)
	fmt.Fprintln(w, borderStyle.Render(configStr))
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
	value = singleLineSanitized(value)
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
	borderStyle := roundedBoxStyle(termW, theme)

	known := make(map[string]bool)
	for _, k := range config.SettingKeys() {
		known[k] = true
	}
	rendered := make(map[string]bool, len(known))
	const keyColWidth = 28
	sepStyle := style.NewStyle().Foreground(theme.Border)
	writePairs := func(sb *strings.Builder, pairs []configKVPair) {
		writeConfigPairs(sb, pairs, termW, keyColWidth, keyStyle, sepStyle)
	}

	var body strings.Builder
	sectionIdx := 0
	emitSection := func(title string, keys []string) {
		var pairs []configKVPair
		for _, key := range keys {
			if !known[key] || rendered[key] {
				continue
			}
			rendered[key] = true
			pairs = append(pairs, formatConfigDisplayPair(cfg, key, termW, valStyle))
		}
		if len(pairs) == 0 {
			return
		}
		if sectionIdx > 0 {
			body.WriteByte('\n')
		}
		sectionIdx++
		body.WriteString(secStyle.Render(title) + "\n")
		writePairs(&body, pairs)
	}
	for _, sec := range config.SettingsCategories {
		emitSection(sec.EffectiveDisplayName(), sec.EffectiveDisplayKeys())
	}
	emitSection("Limits", []string{"limits"})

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
		"tip: open categorized TUI with /config [general|appearance|behavior|agents|context|tools|security|limits], or /config show <category>",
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
	case "agents", "agent", "subagents", "subagent":
		RenderConfigSubagents(w, cfg, theme)
		return true
	case "tls":
		cat = "security"
	}
	termW := markdown.RenderWidth(w)
	valStyle := style.NewStyle().Foreground(theme.Text)
	for _, sec := range config.SettingsCategories {
		if sec.ID == cat {
			keys := sec.EffectiveDisplayKeys()
			pairs := make([]configKVPair, 0, len(keys))
			for _, key := range keys {
				pairs = append(pairs, formatConfigDisplayPair(cfg, key, termW, valStyle))
			}
			renderConfigBox(
				w,
				"loop settings / "+strings.ToLower(sec.EffectiveDisplayName()),
				fmt.Sprintf("tip: edit interactively via /config %s or /config set <key> <value>", sec.ID),
				pairs,
				29,
				theme,
			)
			return true
		}
	}
	return false
}

func RenderConfigSubagents(w io.Writer, cfg *config.Config, theme style.UITheme) {
	valStyle := style.NewStyle().Foreground(theme.Text)
	mode := cfg.Subagents.ExecutionMode
	if mode == "" {
		mode = "sequential"
	}
	activeProfile := cfg.Subagents.ActiveProfile
	if activeProfile == "" {
		activeProfile = "(default)"
	}
	pairs := []configKVPair{
		{"enabled:", valStyle.Render(fmt.Sprintf("%v", cfg.Subagents.Enabled))},
		{"execution_mode:", valStyle.Render(SanitizeTerminalText(mode))},
		{"active_profile:", valStyle.Render(SanitizeTerminalText(activeProfile))},
		{"max_parallel:", valStyle.Render(fmt.Sprintf("%d", cfg.Subagents.MaxParallel))},
		{"parallel_inference:", valStyle.Render(fmt.Sprintf("%v", cfg.Subagents.ParallelInference))},
		{"max_depth:", valStyle.Render(fmt.Sprintf("%d", cfg.Subagents.MaxDepth))},
		{"default_max_steps:", valStyle.Render(fmt.Sprintf("%d", cfg.Subagents.DefaultMaxSteps))},
		{"default_max_tokens:", valStyle.Render(fmt.Sprintf("%d", cfg.Subagents.DefaultMaxTokens))},
		{"default_timeout:", valStyle.Render(fmt.Sprintf("%ds", cfg.Subagents.DefaultTimeout))},
		{"profiles:", valStyle.Render(fmt.Sprintf("%d configured", len(cfg.Subagents.Profiles)))},
	}
	renderConfigBox(
		w,
		"loop settings / agents",
		"tip: configure subagents interactively via /agent or /config agents",
		pairs,
		22,
		theme,
	)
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
