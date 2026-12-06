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

func RenderConfig(w io.Writer, cfg *config.Config, theme style.UITheme) {
	termW := markdown.RenderWidth(w)
	valStyle := style.NewStyle().Foreground(theme.Text)

	pairs := make([]configKVPair, 0, len(config.SettingKeys()))
	for _, key := range config.SettingKeys() {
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
		if key == "api_key" && value != "" {
			value = "<set>"
		}
		value = strings.Join(strings.Fields(SanitizeTerminalText(value)), " ")
		valueWidth := max(1, termW-38)
		if termW >= 140 {
			valueWidth = max(1, (termW-10)/2-30)
		}
		value = style.TruncateCells(value, valueWidth)
		pairs = append(pairs, configKVPair{key + ":", valStyle.Render(value)})
	}

	renderConfigBox(
		w,
		"loop runtime settings",
		"tip: change any setting via /config <key> <value>, /config limits, or /config show limits",
		pairs,
		29,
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
