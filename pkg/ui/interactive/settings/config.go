package settings

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"

	"github.com/alecthomas/chroma/v3/quick"

	"loop/pkg/config"
	"loop/pkg/domain/limits"
	"loop/pkg/terminal"
	"loop/pkg/ui/interactive"
	"loop/pkg/ui/style"
)

func RunInteractiveConfig(cfg *config.Config, theme style.UITheme, rlInput io.Reader, rlOutput io.Writer) (*config.Config, error) {
	copied, err := config.Clone(cfg)
	if err != nil {
		return nil, err
	}
	cloned := *copied
	isTTY, err := interactive.WithAltScreenTerminal(rlInput, rlOutput, func() error {
		sigChan := make(chan os.Signal, 1)
		terminal.NotifyResize(sigChan)
		defer signal.Stop(sigChan)

		sr := interactive.NewSessionReader(rlInput)
		defer sr.Close()

		items := buildConfigSettingItems(&cloned)
		searchLimitItems := BuildLimitSettingItems(&cloned, true)
		limitsMenuEntry := &interactive.SettingItem{
			ID:          "limits",
			Name:        "limits",
			Description: "Configure operational ceilings (workers, output/read/grep caps, tasks, compaction, MCP timeouts, reasoning budgets)",
			Value:       func() string { return config.FormatLimitsSummary(cloned.Limits) },
			OnAction: func() error {
				return RunLimitsMenu(sr, rlOutput, style.ResolveConfiguredTheme(cloned.Theme, cloned.SyntaxTheme), &cloned)
			},
		}

		extraRender := func(buf *strings.Builder) {
			previewTheme := style.ResolveConfiguredTheme(cloned.Theme, cloned.SyntaxTheme)
			borderStyle := style.NewStyle().Foreground(previewTheme.Border)
			labelStyle := style.NewStyle().Foreground(previewTheme.TextMuted)

			synTheme := previewTheme.ChromaStyle
			if synTheme == "" {
				synTheme = "github-dark"
			}

			var codeBuf bytes.Buffer
			sampleCode := `func main() { fmt.Println("Hello, loop!") }`
			if formatter := style.ChromaFormatterName(); formatter != "" {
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

		advanced := false
		basic := map[string]bool{
			"mcp": true, "logo": true, "reduced_motion": true, "logo_brightness": true,
			"model": true, "theme": true, "syntax_theme": true, "bash_syntax_color": true,
			"show_thinking": true, "markdown_render": true, "collapse_results": true,
			"show_tokens": true, "show_workspace": true, "show_session": true,
			"auto_approve": true, "guided_mode": true, "batch_fail_fast": true,
			"limits": true, "prompt_max_lines": true, "reasoning_effort": true,
			"timeout": true, "native_scroll": true,
		}
		toggle := &interactive.SettingItem{ID: "advanced", Name: "advanced settings", Description: "Switch between everyday and all settings", Value: func() string {
			if advanced {
				return "shown"
			}
			return "hidden"
		}, OnToggle: func() { advanced = !advanced }}
		return interactive.RunSettingsMenuLoop(sr, rlOutput, theme, "settings", func() []*interactive.SettingItem {
			result := make([]*interactive.SettingItem, 0, len(items)+len(searchLimitItems)+2)
			result = append(result, toggle, limitsMenuEntry)
			for _, item := range items {
				// Search includes advanced settings even while browsing basics.
				item.SearchOnly = !advanced && !basic[item.ID]
				result = append(result, item)
			}
			for _, item := range searchLimitItems {
				item.SearchOnly = true
				result = append(result, item)
			}
			return result
		}, extraRender)
	})
	if !isTTY {
		return nil, fmt.Errorf("settings editor requires an interactive terminal")
	}
	if err != nil {
		return nil, err
	}
	cloned.NormalizeSafety()
	cloned.Limits = limits.Resolve(cloned.Limits)
	return &cloned, nil
}

// RunInteractiveLimitsConfig opens the interactive TUI directly on the limits editor.
func RunInteractiveLimitsConfig(cfg *config.Config, theme style.UITheme, rlInput io.Reader, rlOutput io.Writer) (*config.Config, error) {
	copied, err := config.Clone(cfg)
	if err != nil {
		return nil, err
	}
	cloned := *copied
	isTTY, err := interactive.WithAltScreenTerminal(rlInput, rlOutput, func() error {
		sr := interactive.NewSessionReader(rlInput)
		defer sr.Close()
		return RunLimitsMenu(sr, rlOutput, theme, &cloned)
	})
	if !isTTY {
		return nil, fmt.Errorf("settings editor requires an interactive terminal")
	}
	if err != nil {
		return nil, err
	}
	cloned.Limits = limits.Resolve(cloned.Limits)
	return &cloned, nil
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
