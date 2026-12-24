package ui

import (
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/ui/interceptor"
	"github.com/gni/loop/pkg/ui/render"
	"github.com/gni/loop/pkg/ui/style"
)

func HandleMCPCommand(
	a *agent.Agent,
	parts []string,
	messages *[]db.Message,
	theme UITheme,
	w io.Writer,
	kiReader *interceptor.KeyInterceptorReader,
) {
	if a == nil {
		fmt.Fprintln(w, "MCP configuration is unavailable")
		return
	}
	if cfg, err := a.Configuration(); err != nil || cfg == nil {
		fmt.Fprintln(w, "MCP configuration is unavailable")
		return
	}
	calcHistoryTokens := func() (int, int, bool) {
		var msgs []db.Message
		if messages != nil {
			msgs = *messages
		}
		return interceptor.CalculateActiveTokenUsage(a, msgs, interceptor.ActiveToolAllowlist(kiReader))
	}

	applyMCP := func(next *config.Config) bool {
		start := time.Now()
		stopSpinner := make(chan struct{})
		spinnerDone := make(chan struct{})
		go func() {
			defer close(spinnerDone)
			ticker := time.NewTicker(style.ActivitySpinnerInterval)
			defer ticker.Stop()
			frame := 0
			for {
				select {
				case <-stopSpinner:
					return
				case <-ticker.C:
					live := a.LiveSettings()
					activeTheme := style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)
					elapsed := style.FormatElapsedDuration(time.Since(start), live.ShowMicroseconds)
					label := style.NewStyle().Foreground(activeTheme.Border).Render(fmt.Sprintf("updating MCP servers (%s)", elapsed))
					DrawStaticStatsLine(os.Stderr, activeTheme, style.ActivitySpinnerFrame(activeTheme, frame), label)
					frame++
				}
			}
		}()
		applyErr := a.UpdateConfig(next)
		close(stopSpinner)
		<-spinnerDone
		DrawStaticStatsLine(os.Stderr, theme, "", "")
		if !agent.ConfigApplied(applyErr) {
			fmt.Fprintf(w, "MCP update failed: %v\n", applyErr)
			return false
		}
		if applyErr != nil {
			fmt.Fprintln(w, applyErr)
		}
		syncAgentStatus(a, theme, calcHistoryTokens)
		if err := a.SaveConfig(); err != nil {
			fmt.Fprintf(w, "MCP settings applied in memory, but could not save: %v\n", err)
			return false
		}
		return true
	}

	sub := "list"
	if len(parts) >= 2 {
		sub = strings.ToLower(parts[1])
	}
	next, err := a.Configuration()
	if err != nil {
		fmt.Fprintln(w, err)
		return
	}
	if next.MCPServers == nil {
		next.MCPServers = make(map[string]config.MCPServerConfig)
	}

	switch sub {
	case "list", "status":
		state := "disabled"
		if next.MCP {
			state = "enabled"
		}
		fmt.Fprintf(w, "MCP: %s\n", state)
		render.RenderMCPServers(w, next, theme)
		mcpStatuses := a.GetMCPServersStatus()
		if len(next.MCPServers) > 0 {
			fmt.Fprintln(w, style.NewStyle().Foreground(theme.Primary).Bold(true).Render("\nmcp connection status:"))
			keys := make([]string, 0, len(next.MCPServers))
			for k := range next.MCPServers {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			for _, name := range keys {
				status, active := mcpStatuses[name]
				cfg := next.MCPServers[name]
				statusStyle := style.NewStyle()
				if !next.MCP {
					status = "MCP disabled"
				} else if !cfg.Enabled {
					status = "disabled"
					statusStyle = statusStyle.Foreground(theme.Error)
				} else if !active {
					status = "not connected"
				}
				name = style.SanitizeSingleLine(name)
				status = style.SanitizeSingleLine(status)
				fmt.Fprintf(w, "  - %-10s : %s\n", style.NewStyle().Foreground(theme.Secondary).Bold(true).Render(name), statusStyle.Render(status))
			}
		}
	case "add":
		if len(parts) < 4 {
			fmt.Fprintln(w, "usage: /mcp add <name> <url> [headerKey:headerVal]...")
			return
		}
		name, url := parts[2], parts[3]
		next.MCPServers[name] = config.MCPServerConfig{
			Enabled: true,
			URL:     url,
			Headers: config.ParseHeaderArgs(parts[4:]),
		}
		if !applyMCP(next) {
			return
		}
		fmt.Fprintf(w, "MCP Server '%s' successfully added/updated.\n", name)
	case "enable", "disable":
		if len(parts) > 3 {
			fmt.Fprintf(w, "usage: /mcp %s [name]\n", sub)
			return
		}
		if len(parts) == 2 {
			if err := next.SetValue("mcp", fmt.Sprint(sub == "enable")); err != nil {
				fmt.Fprintln(w, err)
				return
			}
			if applyMCP(next) {
				fmt.Fprintf(w, "MCP %sd. Server settings kept.\n", sub)
			}
			return
		}
		name := parts[2]
		cfg, ok := next.MCPServers[name]
		if !ok {
			fmt.Fprintf(w, "error: MCP server '%s' not found.\n", name)
			return
		}
		cfg.Enabled = (sub == "enable")
		next.MCPServers[name] = cfg
		if !applyMCP(next) {
			return
		}
		fmt.Fprintf(w, "MCP Server '%s' %sd.\n", name, sub)
		if cfg.Enabled && !next.MCP {
			fmt.Fprintln(w, "MCP is disabled globally. Use /mcp enable to activate enabled servers.")
		}
	case "remove", "delete":
		if len(parts) < 3 {
			fmt.Fprintln(w, "usage: /mcp remove <name>")
			return
		}
		name := parts[2]
		if _, ok := next.MCPServers[name]; !ok {
			fmt.Fprintf(w, "error: MCP server '%s' not found.\n", name)
			return
		}
		delete(next.MCPServers, name)
		if !applyMCP(next) {
			return
		}
		fmt.Fprintf(w, "MCP Server '%s' removed.\n", name)
	case "tools":
		mcpTools := a.GetMCPTools()
		fmt.Fprintln(w, style.NewStyle().Foreground(theme.Primary).Bold(true).Render("available mcp tools:"))
		if len(mcpTools) == 0 {
			fmt.Fprintln(w, "  (no tools registered)")
		} else {
			for _, t := range mcpTools {
				fmt.Fprintf(w, "  - %s: %s\n",
					style.NewStyle().Foreground(theme.Highlight).Bold(true).Render(style.SanitizeSingleLine(t.Function.Name)),
					style.SanitizeSingleLine(t.Function.Description),
				)
			}
		}
	default:
		fmt.Fprintf(w, "unknown subcommand '%s'.\n", sub)
		printMCPHelp(w, theme)
	}
}

func printMCPHelp(w io.Writer, theme UITheme) {
	fmt.Fprintln(w)
	fmt.Fprintln(w, style.NewStyle().Foreground(theme.Primary).Bold(true).Render("Usage:"))
	fmt.Fprintln(w, "  /mcp                                       Show MCP status and configured servers")
	fmt.Fprintln(w, "  /mcp list                                  Show MCP status and configured servers")
	fmt.Fprintln(w, "  /mcp tools                                 List all registered MCP tools")
	fmt.Fprintln(w, "  /mcp add <name> <url> [headerKey:val]...   Add or update an MCP server configuration")
	fmt.Fprintln(w, "  /mcp enable [name]                         Enable MCP, or one named server")
	fmt.Fprintln(w, "  /mcp disable [name]                        Disable MCP, or one named server")
	fmt.Fprintln(w, "  /mcp remove <name>                         Remove an MCP server configuration")
}
