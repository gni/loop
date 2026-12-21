package commands

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/ui"
	"github.com/gni/loop/pkg/ui/interceptor"
	"github.com/gni/loop/pkg/ui/style"
)

func handleThemeCommand(
	a *agent.Agent,
	parts []string,
	messages *[]db.Message,
	theme *style.UITheme,
	w io.Writer,
	kiReader *interceptor.KeyInterceptorReader,
	calcHistoryTokens func() (int, int, bool),
) {
	if a == nil {
		return
	}

	live := a.LiveSettings()
	current := style.CanonicalThemeName(live.Theme)
	if current == "" {
		current = "studio"
	}

	printThemeList := func() {
		headerStyle := style.NewStyle().Foreground(theme.Primary).Bold(true).Underline(true)
		sectionStyle := style.NewStyle().Foreground(theme.Secondary).Bold(true)
		mutedStyle := style.NewStyle().Foreground(theme.TextMuted)
		activeStyle := style.NewStyle().Foreground(theme.Success).Bold(true)
		fmt.Fprintln(w, headerStyle.Render("available themes:"))
		for _, group := range []struct{ label, era string }{{"new generation", "new-gen"}, {"old school", "old-school"}} {
			var names []string
			for _, name := range style.GetThemeNames() {
				if style.ThemeEra(name) == group.era {
					names = append(names, name)
				}
			}
			if len(names) == 0 {
				continue
			}
			fmt.Fprintln(w, " "+sectionStyle.Render(group.label))
			for _, name := range names {
				t := style.GetTheme(name)
				dots := style.NewStyle().Foreground(t.Primary).Render("●") +
					style.NewStyle().Foreground(t.Secondary).Render("●") +
					style.NewStyle().Foreground(t.Highlight).Render("●") +
					style.NewStyle().Foreground(t.Success).Render("●") +
					style.NewStyle().Foreground(t.Warning).Render("●") +
					style.NewStyle().Foreground(t.Error).Render("●")
				nameStyled := style.NewStyle().Foreground(t.Primary).Bold(true).Render(fmt.Sprintf("%-18s", name))
				suffix := ""
				if name == current {
					suffix = " " + activeStyle.Render("[active]")
				}
				fmt.Fprintf(w, "  %s  %s %s%s\n", dots, nameStyled, mutedStyle.Render(style.ThemeDescription(name)), suffix)
			}
		}
		fmt.Fprintln(w, mutedStyle.Render("usage: /theme [name | next | prev | list]"))
	}

	applyTheme := func(target string) {
		if err := a.UpdateLiveSettings(func(next *agent.LiveSettings) {
			next.Theme = target
			if !style.IsSyntaxDisabled(next.SyntaxTheme) {
				next.SyntaxTheme = "auto"
			}
		}); err != nil {
			fmt.Fprintf(w, "theme update failed: %v\n", err)
			return
		}
		saveErr := saveConfigUpdate(a, w)
		updatedLive := a.LiveSettings()
		ui.GetUI().SetActiveThemeName(target)
		*theme = style.ResolveConfiguredTheme(updatedLive.Theme, updatedLive.SyntaxTheme)
		if kiReader != nil {
			kiReader.SetTheme(*theme)
		}
		notice := fmt.Sprintf("theme switched to %s.", target)
		if saveErr != nil {
			notice = fmt.Sprintf("%s (could not save config to %s: %v)", notice, a.SaveConfigPath(), saveErr)
		}
		if kiReader != nil {
			ui.RedrawScreenWithNotice(w, a, kiReader, notice)
			syncCommandStatus(a, messages, *theme, os.Stderr, kiReader, calcHistoryTokens, false)
			return
		}
		fmt.Fprintln(w, notice)
		syncCommandStatus(a, messages, *theme, w, kiReader, calcHistoryTokens, true)
	}

	if len(parts) < 2 {
		printThemeList()
		return
	}
	sub := strings.ToLower(strings.TrimSpace(parts[1]))
	switch sub {
	case "list", "ls":
		printThemeList()
	case "next":
		applyTheme(style.NextThemeName(current, 1))
	case "prev", "previous":
		applyTheme(style.NextThemeName(current, -1))
	default:
		canon := style.CanonicalThemeName(parts[1])
		if canon == "" {
			fmt.Fprintf(w, "unknown theme %q. run /theme list to see available themes.\n", parts[1])
			return
		}
		applyTheme(canon)
	}
}
