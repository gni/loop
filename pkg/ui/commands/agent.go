package commands

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/db"
	domaintool "github.com/gni/loop/pkg/domain/tool"
	transporthttp "github.com/gni/loop/pkg/transport/http"
	"github.com/gni/loop/pkg/ui"
	"github.com/gni/loop/pkg/ui/interactive"
	"github.com/gni/loop/pkg/ui/interceptor"
	"github.com/gni/loop/pkg/ui/style"
)

func handleAgentCommand(
	a *agent.Agent,
	line string,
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
	syncStatus := func() {
		syncCommandStatus(a, messages, *theme, os.Stderr, kiReader, calcHistoryTokens, false)
	}
	applyAndSave := func(next *config.Config) bool {
		if err := a.UpdateConfig(next); err != nil {
			fmt.Fprintf(w, "subagent config update failed: %v\n", err)
			return false
		}
		saveErr := saveConfigUpdate(a, w)
		syncStatus()
		return saveErr == nil
	}
	collectSkills := func() []string {
		var skillNames []string
		for _, s := range a.GetActiveSkills() {
			if !s.DisableModelInvocation {
				skillNames = append(skillNames, s.Name)
			}
		}
		slices.Sort(skillNames)
		return skillNames
	}
	runModalNoRestore := func(fn func(input io.Reader, output io.Writer) error) error {
		return runCommandModal(kiReader, fn)
	}
	runModal := func(fn func(input io.Reader, output io.Writer) error) error {
		err := runModalNoRestore(fn)
		ui.RestoreAfterModal(w, a, kiReader)
		return err
	}

	if len(parts) < 2 {
		cfg, err := a.Configuration()
		if err != nil {
			fmt.Fprintf(w, "cannot read config: %v\n", err)
			return
		}
		var updatedCfg *config.Config
		menuErr := runModalNoRestore(func(input io.Reader, output io.Writer) error {
			var err error
			updatedCfg, err = interactive.RunInteractiveSubagentsConfig(cfg, collectSkills(), *theme, input, output)
			return err
		})
		if errors.Is(menuErr, interactive.ErrSelectionCancelled) {
			ui.ShowTransientHint(w, a, kiReader, *theme, "Subagent changes discarded (Esc saves)")
			ui.RestoreAfterModal(w, a, kiReader)
			return
		}
		ui.RestoreAfterModal(w, a, kiReader)
		if menuErr == nil && updatedCfg != nil {
			if applyAndSave(updatedCfg) {
				fmt.Fprintf(w, "subagents saved (mode=%s, max_parallel=%d, %d profiles).\n",
					updatedCfg.Subagents.ExecutionMode, updatedCfg.Subagents.MaxParallel, len(updatedCfg.Subagents.Profiles))
			}
		} else if menuErr != nil {
			fmt.Fprintf(w, "subagent menu error: %v\n", menuErr)
		}
		return
	}

	sub := strings.ToLower(strings.TrimSpace(parts[1]))
	switch sub {
	case "mode":
		var mode string
		if len(parts) < 3 {
			curMode := a.SubagentsConfig().ExecutionMode
			initial := 0
			if curMode == "parallel" {
				initial = 1
			}
			labels := []string{
				"sequential  - Ansible turn-by-turn (one subagent at a time)",
				"parallel    - concurrent batch (multiple visible subagents at once)",
			}
			chosen := -1
			err := runModal(func(input io.Reader, output io.Writer) error {
				var selErr error
				chosen, selErr = interactive.RunInteractiveSelectOption("Subagent execution mode", labels, initial, *theme, input, output)
				return selErr
			})
			if err != nil {
				if !errors.Is(err, interactive.ErrSelectionCancelled) {
					fmt.Fprintf(w, "subagent mode menu failed: %v\n", err)
				}
				return
			}
			modes := config.SubagentExecutionModes()
			if chosen < 0 || chosen >= len(modes) {
				return
			}
			mode = modes[chosen]
		} else {
			var err error
			mode, err = config.NormalizeSubagentExecutionMode(parts[2], false)
			if err != nil {
				fmt.Fprintln(w, err)
				return
			}
		}
		next, err := a.Configuration()
		if err != nil {
			fmt.Fprintln(w, err)
			return
		}
		next.Subagents.ExecutionMode = mode
		if applyAndSave(next) {
			desc := "Ansible turn-by-turn (one by one)"
			if mode == "parallel" {
				desc = fmt.Sprintf("parallel (up to %d concurrent)", max(1, next.Subagents.MaxParallel))
			}
			fmt.Fprintf(w, "subagent execution mode set to %s (%s).\n", mode, desc)
		}

	case "list", "status":
		cfg := a.SubagentsConfig()
		header := style.NewStyle().Foreground(theme.Primary).Bold(true)
		muted := style.NewStyle().Foreground(theme.TextMuted)
		sec := style.NewStyle().Foreground(theme.Secondary).Bold(true)

		state := "enabled"
		if !cfg.Enabled || cfg.MaxDepth <= 0 {
			state = "disabled"
		}
		active := cfg.ActiveProfile
		if active == "" {
			active = "default"
		}
		fmt.Fprintf(w, "%s %s · active=%s · mode=%s · max_parallel=%d · parallel_inference=%t · depth=%d · default_tokens=%d · default_steps=%d\n",
			header.Render("◈ agents:"), state, active, cfg.ExecutionMode, cfg.MaxParallel, cfg.ParallelInference, cfg.MaxDepth, cfg.DefaultMaxTokens, cfg.DefaultMaxSteps)

		if len(cfg.Profiles) == 0 {
			fmt.Fprintln(w, muted.Render("  no saved profiles yet. run /agent to configure profiles or /agent add <name> <kind> <prompt>."))
		} else {
			fmt.Fprintln(w, header.Render("\nconfigured profiles:"))
			for _, name := range slices.Sorted(maps.Keys(cfg.Profiles)) {
				p := cfg.Profiles[name]
				var tags []string
				tags = append(tags, p.TaskKind)
				if p.ExecutionMode != "" && p.ExecutionMode != "inherit" {
					tags = append(tags, p.ExecutionMode)
				}
				if p.ReadOnly {
					tags = append(tags, "read-only")
				}
				if p.MaxTokens > 0 {
					tags = append(tags, fmt.Sprintf("%d tok", p.MaxTokens))
				}
				if p.MaxSteps > 0 {
					tags = append(tags, fmt.Sprintf("%d steps", p.MaxSteps))
				}
				if len(p.Skills) > 0 {
					tags = append(tags, "skills:"+strings.Join(p.Skills, ","))
				}
				if p.Provider != "" {
					tags = append(tags, "provider:"+style.SanitizeSingleLine(p.Provider))
				}
				if p.Endpoint != "" {
					tags = append(tags, "endpoint:"+style.SanitizeSingleLine(transporthttp.RedactURL(p.Endpoint)))
				}
				if p.Model != "" {
					tags = append(tags, "model:"+style.SanitizeSingleLine(p.Model))
				}
				mark := " "
				if cfg.ActiveProfile == name {
					mark = header.Render("➔")
					tags = append([]string{"ACTIVE"}, tags...)
				}
				fmt.Fprintf(w, "  %s - %s [%s]\n", mark, sec.Render(fmt.Sprintf("%-16s", style.SanitizeSingleLine(name))), strings.Join(tags, " · "))
				if p.Description != "" {
					fmt.Fprintf(w, "    %s\n", muted.Render(style.SanitizeSingleLine(p.Description)))
				}
			}
		}

		if runs := a.SubagentRuns(); len(runs) > 0 {
			fmt.Fprintln(w, header.Render("\nrecent runs:"))
			for _, r := range runs {
				fmt.Fprintf(w, "  - %s %-14s %-8s %s · %d steps · ~%d tok · %s\n",
					sec.Render(fmt.Sprintf("%-8s", style.SanitizeSingleLine(r.ID))),
					style.SanitizeSingleLine(r.Name),
					style.SanitizeSingleLine(r.TaskKind),
					style.SanitizeSingleLine(r.Status),
					r.Step, r.TokensUsed, style.FormatElapsedDuration(r.Duration, false))
			}
		}

	case "add", "create":
		if len(parts) < 5 {
			cfg, err := a.Configuration()
			if err != nil {
				fmt.Fprintln(w, err)
				return
			}
			var updatedCfg *config.Config
			var createdName string
			err = runModal(func(input io.Reader, output io.Writer) error {
				var wizErr error
				updatedCfg, createdName, wizErr = interactive.RunInteractiveAddSubagentProfile(cfg, collectSkills(), *theme, input, output)
				return wizErr
			})
			if err == nil && updatedCfg != nil {
				if applyAndSave(updatedCfg) {
					fmt.Fprintf(w, "saved subagent profile '%s'.\n", createdName)
				}
			} else if err != nil && !errors.Is(err, interactive.ErrSelectionCancelled) {
				fmt.Fprintf(w, "add subagent menu failed: %v\n", err)
			}
			return
		}
		name := domaintool.NormalizeSlug(parts[2], 40)
		if name == "" {
			fmt.Fprintln(w, "invalid profile name")
			return
		}
		kind := config.NormalizeSubagentTaskKind(parts[3])
		if !config.IsValidSubagentTaskKind(kind) {
			fmt.Fprintf(w, "invalid task kind %q (use: %s)\n", parts[3], strings.Join(config.SubagentTaskKinds(), ", "))
			return
		}
		prompt := strings.TrimSpace(strings.Join(parts[4:], " "))
		next, err := a.Configuration()
		if err != nil {
			fmt.Fprintln(w, err)
			return
		}
		if next.Subagents.Profiles == nil {
			next.Subagents.Profiles = make(map[string]config.SubagentProfile)
		}
		next.Subagents.Profiles[name] = config.SubagentProfile{
			Name:          name,
			TaskKind:      kind,
			ExecutionMode: "inherit",
			ReadOnly:      config.IsReadOnlyTaskKind(kind),
			SystemPrompt:  prompt,
		}
		if applyAndSave(next) {
			fmt.Fprintf(w, "saved subagent profile '%s' (%s).\n", name, kind)
		}

	case "endpoint", "connect", "provider":
		if len(parts) < 4 {
			cfg, err := a.Configuration()
			if err != nil {
				fmt.Fprintln(w, err)
				return
			}
			initialProf := ""
			if len(parts) >= 3 {
				initialProf = strings.TrimSpace(parts[2])
			}
			var updatedCfg *config.Config
			var summary string
			err = runModal(func(input io.Reader, output io.Writer) error {
				var epErr error
				updatedCfg, summary, epErr = interactive.RunInteractiveSubagentEndpoint(cfg, initialProf, *theme, input, output)
				return epErr
			})
			if err == nil && updatedCfg != nil {
				if applyAndSave(updatedCfg) && summary != "" {
					fmt.Fprintln(w, summary)
				}
			} else if err != nil && !errors.Is(err, interactive.ErrSelectionCancelled) {
				fmt.Fprintf(w, "%v (usage: /agent endpoint <profile> <http(s)://url|provider|clear> [model] [api_key])\n", err)
			}
			return
		}
		profName := strings.TrimSpace(parts[2])
		target := strings.TrimSpace(parts[3])
		next, err := a.Configuration()
		if err != nil {
			fmt.Fprintln(w, err)
			return
		}
		prof, exists := next.Subagents.Profiles[profName]
		if !exists {
			fmt.Fprintf(w, "subagent profile %q not found (create it first with /agent add %s <kind> <prompt>).\n", profName, profName)
			return
		}
		lowerTarget := strings.ToLower(target)
		var msg string
		switch {
		case lowerTarget == "clear" || lowerTarget == "inherit" || lowerTarget == "none" || lowerTarget == "default":
			prof.Provider, prof.Endpoint, prof.APIKey = "", "", ""
			msg = fmt.Sprintf("subagent '%s' reset to inherit the active endpoint.", profName)
		case strings.HasPrefix(lowerTarget, "http://") || strings.HasPrefix(lowerTarget, "https://"):
			if err := config.ValidateSubagentEndpoint(target); err != nil {
				fmt.Fprintln(w, err)
				return
			}
			prof.Provider, prof.Endpoint = "", target
			if len(parts) >= 6 {
				prof.APIKey = strings.TrimSpace(parts[5])
			}
			msg = fmt.Sprintf("subagent '%s' connected to endpoint %s", profName, transporthttp.RedactURL(prof.Endpoint))
		default:
			if _, ok := next.Providers[target]; !ok {
				known := slices.Sorted(maps.Keys(next.Providers))
				if len(known) > 0 {
					fmt.Fprintf(w, "unknown provider %q; pass an http(s):// URL, 'clear', or a saved provider (%s).\n", target, strings.Join(known, ", "))
				} else {
					fmt.Fprintf(w, "unknown provider %q; pass an http(s):// URL or 'clear'.\n", target)
				}
				return
			}
			prof.Provider, prof.Endpoint, prof.APIKey = target, "", ""
			msg = fmt.Sprintf("subagent '%s' connected to provider '%s'", profName, prof.Provider)
		}
		if len(parts) >= 5 {
			prof.Model = strings.TrimSpace(parts[4])
		}
		next.Subagents.Profiles[profName] = prof
		if applyAndSave(next) {
			if !strings.HasSuffix(msg, ".") {
				if prof.Model != "" {
					msg += fmt.Sprintf(" (model=%s)", prof.Model)
				}
				msg += "."
			}
			fmt.Fprintln(w, msg)
		}

	case "switch", "use", "activate":
		next, err := a.Configuration()
		if err != nil {
			fmt.Fprintln(w, err)
			return
		}
		var target string
		if len(parts) >= 3 {
			target = parts[2]
		} else {
			if len(next.Subagents.Profiles) == 0 {
				fmt.Fprintln(w, "no saved agent profiles yet. run /agent add or /agent to create one.")
				return
			}
			names := append([]string{"default"}, slices.Sorted(maps.Keys(next.Subagents.Profiles))...)
			labels := make([]string, len(names))
			initial := 0
			for i, name := range names {
				if name == "default" {
					labels[i] = "default          [baseline main agent]"
					if next.Subagents.ActiveProfile == "" {
						initial = i
					}
					continue
				}
				p := next.Subagents.Profiles[name]
				labels[i] = fmt.Sprintf("%-16s [%s · %s]", name, p.TaskKind, p.ExecutionMode)
				if next.Subagents.ActiveProfile == name {
					initial = i
				}
			}
			chosen := -1
			selErr := runModal(func(input io.Reader, output io.Writer) error {
				var e error
				chosen, e = interactive.RunInteractiveSelectOption("Switch active agent profile", labels, initial, *theme, input, output)
				return e
			})
			if selErr != nil {
				if !errors.Is(selErr, interactive.ErrSelectionCancelled) {
					fmt.Fprintf(w, "switch agent menu failed: %v\n", selErr)
				}
				return
			}
			if chosen < 0 || chosen >= len(names) {
				return
			}
			target = names[chosen]
		}
		if err := next.ApplyAgentProfile(target); err != nil {
			fmt.Fprintf(w, "error: %v\n", err)
			return
		}
		if applyAndSave(next) {
			active := next.Subagents.ActiveProfile
			if active == "" {
				fmt.Fprintln(w, "switched active agent to default.")
			} else {
				fmt.Fprintf(w, "switched active agent to '%s' (model=%s, provider=%s).\n", active, next.Model, next.ActiveProvider)
			}
		}

	case "remove", "delete", "rm":
		next, err := a.Configuration()
		if err != nil {
			fmt.Fprintln(w, err)
			return
		}
		target := ""
		if len(parts) >= 3 {
			target = strings.TrimSpace(parts[2])
		} else {
			if len(next.Subagents.Profiles) == 0 {
				fmt.Fprintln(w, "no saved subagent profiles to remove.")
				return
			}
			names := slices.Sorted(maps.Keys(next.Subagents.Profiles))
			labels := make([]string, len(names))
			for i, name := range names {
				p := next.Subagents.Profiles[name]
				labels[i] = fmt.Sprintf("%-16s [%s · %s]", name, p.TaskKind, p.ExecutionMode)
			}
			chosen := -1
			selErr := runModal(func(input io.Reader, output io.Writer) error {
				var e error
				chosen, e = interactive.RunInteractiveSelectOption("Remove subagent profile", labels, 0, *theme, input, output)
				return e
			})
			if selErr != nil {
				if !errors.Is(selErr, interactive.ErrSelectionCancelled) {
					fmt.Fprintf(w, "remove subagent menu failed: %v\n", selErr)
				}
				return
			}
			if chosen < 0 || chosen >= len(names) {
				return
			}
			target = names[chosen]
		}
		if _, exists := next.Subagents.Profiles[target]; !exists {
			fmt.Fprintf(w, "subagent profile %q not found.\n", target)
			return
		}
		delete(next.Subagents.Profiles, target)
		if next.Subagents.ActiveProfile == target {
			next.Subagents.ActiveProfile = ""
		}
		if applyAndSave(next) {
			fmt.Fprintf(w, "removed subagent profile '%s'.\n", target)
		}

	case "runs":
		if kiReader != nil && kiReader.OnOpenSubagentsModalSync != nil {
			kiReader.OnOpenSubagentsModalSync()
			return
		}
		runs := a.SubagentRuns()
		if len(runs) == 0 {
			fmt.Fprintln(w, "no subagent runs recorded in this session.")
			return
		}
		for _, r := range runs {
			fmt.Fprintf(w, "  %-8s %-14s %-8s %-9s %d steps  ~%d/%d tok  %s\n",
				style.SanitizeSingleLine(r.ID),
				style.SanitizeSingleLine(r.Name),
				style.SanitizeSingleLine(r.TaskKind),
				style.SanitizeSingleLine(r.Status),
				r.Step, r.TokensUsed, r.MaxTokens, style.FormatElapsedDuration(r.Duration, false))
		}

	case "inspect", "show":
		target := ""
		if len(parts) >= 3 {
			target = parts[2]
		} else {
			runs := a.SubagentRuns()
			if len(runs) == 0 {
				fmt.Fprintln(w, "no subagent runs recorded in this session.")
				return
			}
			labels := make([]string, len(runs))
			for i, r := range runs {
				labels[i] = fmt.Sprintf("%-8s %-14s %-8s %s · %d steps · ~%d tok",
					style.SanitizeSingleLine(r.ID),
					style.SanitizeSingleLine(r.Name),
					style.SanitizeSingleLine(r.TaskKind),
					style.SanitizeSingleLine(r.Status),
					r.Step, r.TokensUsed)
			}
			chosen := -1
			selErr := runModal(func(input io.Reader, output io.Writer) error {
				var e error
				chosen, e = interactive.RunInteractiveSelectOption("Inspect subagent run", labels, len(runs)-1, *theme, input, output)
				return e
			})
			if selErr != nil {
				if !errors.Is(selErr, interactive.ErrSelectionCancelled) {
					fmt.Fprintf(w, "inspect subagent menu failed: %v\n", selErr)
				}
				return
			}
			if chosen < 0 || chosen >= len(runs) {
				return
			}
			target = runs[chosen].ID
		}
		rec, ok := a.GetSubagentRun(target)
		if !ok {
			fmt.Fprintf(w, "subagent run %q not found.\n", target)
			return
		}
		fmt.Fprintln(w, agent.FormatSubagentTranscriptIn(rec, a.LiveSettings().Currency))

	default:
		fmt.Fprintln(w, "usage: /agent [list | switch [name|default] | mode <sequential|parallel> | add <name> <kind> <prompt> | endpoint <profile> <url|provider|clear> [model] [api_key] | remove <name> | runs | inspect <id>]")
	}
}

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
	slices.Sort(pluginNames)
	if len(pluginNames) == 0 {
		fmt.Fprintln(w, "no custom plugins registered.")
		return
	}
	fmt.Fprintln(w, style.NewStyle().Foreground(theme.Primary).Bold(true).Render("⊞ custom plugin tools:"))
	for _, name := range pluginNames {
		fmt.Fprintf(w, "  - %-25s : %s\n",
			style.NewStyle().Foreground(theme.Secondary).Bold(true).Render(style.SanitizeSingleLine(name)),
			style.SanitizeSingleLine(executors[name].Definition().Function.Description),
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
			style.NewStyle().Foreground(theme.Secondary).Bold(true).Render(style.SanitizeSingleLine(ext.Name)),
			style.SanitizeSingleLine(ext.Path),
			style.SanitizeSingleLine(ext.Location),
		)
	}
}
