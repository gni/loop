package commands

import (
	"fmt"
	"io"
	"sort"
	"strings"

	"loop/pkg/agent"
	"loop/pkg/ui"
	"loop/pkg/ui/interceptor"
	"loop/pkg/ui/style"
)

func handleReloadCommand(a *agent.Agent, theme *style.UITheme, w io.Writer, kiReader *interceptor.KeyInterceptorReader) {
	if a != nil && theme != nil {
		live := a.LiveSettings()
		*theme = style.ResolveConfiguredTheme(live.Theme, live.SyntaxTheme)
		if kiReader != nil {
			kiReader.SetTheme(*theme)
		}
	}
	if a.ReloadResources != nil {
		var reloadErr error
		activeTheme := style.GetTheme("plain")
		if theme != nil {
			activeTheme = *theme
		}
		runWithCommandSpinner(a, activeTheme, "reloading resources", func() {
			reloadErr = a.ReloadResources()
		})
		if reloadErr != nil {
			fmt.Fprintf(w, "reload failed: %v\n", reloadErr)
		} else {
			fmt.Fprintln(w, "reload ok")
		}
		return
	}
	a.ReloadSkills()
	if err := a.ReloadPlugins(); err != nil {
		fmt.Fprintf(w, "error reloading plugins: %v\n", err)
	} else {
		fmt.Fprintln(w, "reload ok")
	}
}

func handlePluginsCommand(a *agent.Agent, theme *style.UITheme, w io.Writer) {
	executors := a.Registry.GetAllExecutors()
	var pluginNames []string
	for name := range executors {
		if strings.HasPrefix(name, "plugin__") {
			pluginNames = append(pluginNames, name)
		}
	}
	sort.Strings(pluginNames)
	if len(pluginNames) == 0 {
		fmt.Fprintln(w, "no custom plugins registered.")
		return
	}
	fmt.Fprintln(w, style.NewStyle().Foreground(theme.Primary).Bold(true).Render("⊞ custom plugin tools:"))
	for _, name := range pluginNames {
		fmt.Fprintf(w, "  - %-25s : %s\n",
			style.NewStyle().Foreground(theme.Secondary).Bold(true).Render(name),
			executors[name].Definition().Function.Description,
		)
	}
}

func handleExtensionsCommand(a *agent.Agent, theme *style.UITheme, w io.Writer) {
	exts := ui.ListAgentExtensions(a)
	if len(exts) == 0 {
		fmt.Fprintln(w, "no custom slash command extensions found.")
		return
	}

	fmt.Fprintln(w, style.NewStyle().Foreground(theme.Primary).Bold(true).Render("⌁ custom slash command extensions:"))
	for _, ext := range exts {
		fmt.Fprintf(w, "  - %-20s : %s (%s)\n",
			style.NewStyle().Foreground(theme.Secondary).Bold(true).Render(ext.Name),
			ext.Path,
			ext.Location,
		)
	}
}
