package render

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/gni/loop/pkg/config"
	transporthttp "github.com/gni/loop/pkg/transport/http"
	"github.com/gni/loop/pkg/ui/render/markdown"
	"github.com/gni/loop/pkg/ui/style"
)

func RenderMCPStartupErrors(w io.Writer, startErrors map[string]error, theme style.UITheme) {
	var names []string
	for name, err := range startErrors {
		if err != nil {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return
	}
	slices.Sort(names)
	width := max(1, markdown.RenderWidth(w)-2)
	title := style.NewStyle().Foreground(theme.Error).Bold(true)
	text := style.NewStyle().Foreground(theme.Text)
	muted := style.NewStyle().Foreground(theme.TextMuted)
	fmt.Fprintln(w)
	fmt.Fprintln(w, title.Render(style.TruncateCells("MCP connection warnings", width)))
	for _, name := range names {
		message := singleLineSanitized(name) + ": " + singleLineSanitized(transporthttp.RedactDiagnostic(startErrors[name].Error()))
		for index, line := range WrapText(message, max(1, width-2)) {
			if index == 3 {
				break
			}
			fmt.Fprintln(w, style.TruncateCells("  "+text.Render(line), width))
		}
	}
	fmt.Fprintln(w, muted.Render(style.TruncateCells("Open /mcp to review or reconnect servers.", width)))
	fmt.Fprintln(w)
}

func RenderMCPServers(w io.Writer, cfg *config.Config, theme style.UITheme) {
	borderStyle := roundedBoxStyle(markdown.RenderWidth(w), theme)

	titleStyle := style.NewStyle().
		Foreground(theme.Primary).
		Bold(true)

	var sb strings.Builder
	sb.WriteString(titleStyle.Render("configured mcp servers") + "\n\n")

	if len(cfg.MCPServers) == 0 {
		sb.WriteString(style.NewStyle().Foreground(theme.TextMuted).Italic(true).Render("  (no mcp servers configured)") + "\n")
	} else {
		for _, name := range slices.Sorted(maps.Keys(cfg.MCPServers)) {
			srv := cfg.MCPServers[name]
			headersDisplay := "none"
			if len(srv.Headers) > 0 {
				headersDisplay = fmt.Sprintf("%d configured (hidden)", len(srv.Headers))
			}
			displayName := padRightCells(style.NewStyle().Foreground(theme.Secondary).Bold(true).Render(singleLineSanitized(name)), 12)

			if srv.Command != "" {
				sb.WriteString(fmt.Sprintf("  %s : stdio: %s | Headers: %s\n",
					displayName,
					fmt.Sprintf("%s (%d arguments, %d environment values)", singleLineSanitized(srv.Command), len(srv.Args), len(srv.Env)),
					headersDisplay,
				))
			} else {
				sb.WriteString(fmt.Sprintf("  %s : URL: %s | Headers: %s\n",
					displayName,
					singleLineSanitized(transporthttp.RedactURL(srv.URL)),
					headersDisplay,
				))
			}
		}
	}

	sb.WriteString("\ntip: manage mcp servers via REPL: /mcp list/add/remove or interactive setup: /mcp")

	fmt.Fprintln(w, borderStyle.Render(sb.String()))
}
