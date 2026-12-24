package render

import (
	"fmt"
	"io"

	"github.com/gni/loop/pkg/ui/render/markdown"
	"github.com/gni/loop/pkg/ui/slash"
	"github.com/gni/loop/pkg/ui/style"
)

func RenderHelp(w io.Writer, theme style.UITheme) {
	headerStyle := style.NewStyle().
		Foreground(theme.Primary).
		Bold(true).
		Underline(true)

	cmdStyle := style.NewStyle().
		Foreground(theme.Primary).
		Bold(true)

	descStyle := style.NewStyle().
		Foreground(theme.Text)

	fmt.Fprintln(w, headerStyle.Render("slash commands reference:"))
	fmt.Fprintln(w)

	termW := markdown.RenderWidth(w)
	maxUsage := 16
	for _, cmd := range slash.Builtins() {
		usage := cmd.Name
		if cmd.Args != "" {
			usage += " " + cmd.Args
		}
		if cw := style.CellWidth(usage); cw > maxUsage {
			maxUsage = cw
		}
	}
	colWidth := min(maxUsage+2, max(16, termW/2))
	for _, cmd := range slash.Builtins() {
		usage := cmd.Name
		if cmd.Args != "" {
			usage += " " + cmd.Args
		}
		fmt.Fprintf(w, "  %s %s\n", padRightCells(cmdStyle.Render(usage), colWidth), descStyle.Render(cmd.Description))
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, "  Try /config native_scroll true, /config show_workspace false or /config bash_syntax_color false.")

	RenderHotkeys(w, theme)
}

// RenderHotkeys prints all available terminal keyboard shortcuts.
func RenderHotkeys(w io.Writer, theme style.UITheme) {
	cmdStyle := style.NewStyle().Foreground(theme.Primary).Bold(true)
	descStyle := style.NewStyle().Foreground(theme.Text)
	headerStyle := style.NewStyle().Foreground(theme.Primary).Bold(true).Underline(true)

	fmt.Fprintln(w)
	fmt.Fprintln(w, headerStyle.Render("keyboard shortcuts:"))
	fmt.Fprintln(w)

	shortcuts := [][]string{
		{"Enter", "send prompt"},
		{"Ctrl+F", "search conversation; Enter finds, Esc cancels"},
		{"Ctrl+N / Ctrl+P (search active)", "next / previous search match"},
		{"Mouse wheel / click", "scroll chat history and click prompt/status buttons (default)"},
		{"PageUp / PageDown", "scroll chat output in paged history mode"},
		{"Home / End (browsing)", "oldest output / latest output"},
		{"Esc (browsing)", "return to live output with your draft preserved"},
		{"Alt+Enter", "insert a newline"},
		{"Ctrl+Enter / Shift+Enter", "insert a newline when the terminal reports the modifier"},
		{"Ctrl+N / Ctrl+J", "newline alternatives"},
		{"Ctrl+G", "toggle guided mode on/off"},
		{"Ctrl+C", "interrupt generation / cancel turn"},
		{"Ctrl+Z", "remove newest queued prompt; keep the running turn and draft"},
		{"Ctrl+D", "exit loop cleanly"},
		{"Ctrl+L", "clear screen buffer and redraw"},
		{"Ctrl+O", "toggle collapsible tool outputs"},
		{"Ctrl+R", "cycle reasoning effort (off/low/medium/high/max)"},
		{"Ctrl+T", "toggle streaming thought visibility"},
		{"Ctrl+Y", "cycle UI color theme"},
		{"Tab", "autocomplete slash commands, @file paths, and tool names"},
		{"Up / Down", "move between prompt rows; recall history in a single-line draft"},
		{"Ctrl+P", "recall older prompts; Down at the last row recalls newer prompts"},
	}

	colWidth := min(35, max(16, markdown.RenderWidth(w)/2))
	for _, sc := range shortcuts {
		fmt.Fprintf(w, "  %s %s\n", padRightCells(cmdStyle.Render(sc[0]), colWidth), descStyle.Render(sc[1]))
	}
	fmt.Fprintln(w)
}
