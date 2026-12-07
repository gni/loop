package interactive

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sort"
	"strings"

	"loop/pkg/agent"
	"loop/pkg/agent/tool"
	"loop/pkg/terminal"
	"loop/pkg/ui/style"
)

func RunInteractiveToolsConfig(a *agent.Agent, theme style.UITheme, rlInput io.Reader, rlOutput io.Writer) error {
	var saveErr error
	_, err := WithAltScreenTerminal(rlInput, rlOutput, func() error {
		sigChan := make(chan os.Signal, 1)
		terminal.NotifyResize(sigChan)
		defer signal.Stop(sigChan)

		sr := NewSessionReader(rlInput)
		defer sr.Close()

		itemsProvider := func() []*SettingItem {
			if a == nil || a.Registry == nil {
				return nil
			}
			executors := a.Registry.GetAllExecutors()
			var names []string
			for name := range executors {
				names = append(names, name)
			}
			sort.Strings(names)

			items := make([]*SettingItem, 0, len(names))
			for _, name := range names {
				toolName := name
				exec := executors[toolName]
				desc := ""
				if exec != nil {
					desc = exec.Definition().Function.Description
				}
				if a.Config != nil && a.Config.MaxSubagentDepth <= 0 && tool.IsSubagentTool(toolName) {
					desc += " (Subagents are off. Enabling this tool also enables subagents at depth 1.)"
				}
				if a.Config != nil && !a.Config.MCP && (toolName == "load_mcp" || toolName == "search_tools" || toolName == "list_mcp_resources" || toolName == "list_mcp_resource_templates" || toolName == "read_mcp_resource") {
					desc += " (MCP is off. Enabling this tool also enables MCP.)"
				}
				items = append(items, &SettingItem{
					ID:   toolName,
					Name: toolName,
					Value: func() string {
						if a.IsToolDisabled(toolName) {
							return "disabled"
						}
						return "enabled"
					},
					Description: desc,
					IsBool:      true,
					OnToggle: func() {
						if a.IsToolDisabled(toolName) {
							a.EnableTools(toolName)
						} else {
							a.DisableTools(toolName)
						}
						if a.ConfigPath != "" && a.Config != nil {
							saveErr = a.SaveConfig()
						}
					},
				})
			}
			return items
		}

		extraRender := func(buf *strings.Builder) {
			if saveErr != nil {
				fmt.Fprintf(buf, "  Changes applied in memory; save failed: %v\n", saveErr)
			}
			borderLine := "  " + style.NewStyle().Foreground(theme.Border).Render("──────────────────────────────────────────────────") + "\n"
			hintLine := "  " + style.NewStyle().Foreground(theme.Text).Italic(true).Render("Space/Enter: toggle tool | Esc: return | Type to filter") + "\n"
			buf.WriteString(borderLine + hintLine + borderLine)
		}

		return RunSettingsMenuLoop(sr, rlOutput, theme, "tool permissions & availability", itemsProvider, extraRender)
	})
	if saveErr != nil {
		if errors.Is(err, ErrSelectionCancelled) {
			err = nil
		}
		return errors.Join(err, fmt.Errorf("tool permissions applied in memory, but could not save: %w", saveErr))
	}
	if errors.Is(err, ErrSelectionCancelled) {
		return nil
	}
	return err
}
