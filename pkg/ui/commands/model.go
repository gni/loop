package commands

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/term"

	"loop/pkg/agent"
	"loop/pkg/config"
	"loop/pkg/db"
	"loop/pkg/domain/model"
	"loop/pkg/ui"
	"loop/pkg/ui/interactive"
	"loop/pkg/ui/interceptor"
	"loop/pkg/ui/style"
)

func handleModelCommand(
	a *agent.Agent,
	parts []string,
	messages *[]db.Message,
	theme *style.UITheme,
	w io.Writer,
	kiReader *interceptor.KeyInterceptorReader,
	calcHistoryTokens func() (int, int, bool),
) {
	next, err := a.Configuration()
	if err != nil {
		fmt.Fprintln(w, err)
		return
	}

	activeTheme := style.ResolveConfiguredTheme("", "")
	if theme != nil {
		activeTheme = *theme
	}

	if len(parts) < 2 {
		providerName := displayProviderName(next.ActiveProvider)
		modelName := next.Model
		if modelName == "" {
			modelName = "not set"
		}
		limit := next.ContextWindowLimit
		if discovered, ok := a.FindSessionModel(next.Model); ok && discovered.ContextWindow > 0 {
			limit = discovered.ContextWindow
		}
		fmt.Fprintf(w, "Current model: %s (provider: %s, context limit: %d tokens)\n", modelName, providerName, limit)
		if sessionModels := a.SessionModels(); len(sessionModels) > 0 {
			if presentSessionModelSelection(a, next, sessionModels, "", messages, theme, activeTheme, w, kiReader, calcHistoryTokens) {
				return
			}
			fmt.Fprintln(w, "Usage: /model <model_name> | /model find [filter] | /model list")
			return
		}
		fmt.Fprintln(w, "Usage: /model <model_name> | /model find [filter] | /model list")
		return
	}

	sub := strings.ToLower(strings.TrimSpace(parts[1]))
	switch sub {
	case "find", "discover":
		filter := strings.TrimSpace(strings.Join(parts[2:], " "))
		var discovered []model.Model
		var findErr error
		ctx := commandContext(a, kiReader)
		if theme != nil {
			runWithCommandSpinner(a, activeTheme, "discovering models", func() {
				discovered, findErr = a.FindSessionModels(ctx)
			})
		} else {
			discovered, findErr = a.FindSessionModels(ctx)
		}
		if findErr != nil {
			fmt.Fprintf(w, "model discovery failed: %v\n", findErr)
			return
		}
		providerName := displayProviderName(next.ActiveProvider)
		if len(discovered) == 0 {
			fmt.Fprintf(w, "No models returned by provider '%s' (%s).\n", providerName, next.Endpoint)
			return
		}
		fmt.Fprintf(w, "Found %d model(s) on %s (%s) and enabled them for this session.\n", len(discovered), providerName, next.Endpoint)

		filtered := filterSessionModels(discovered, filter)
		if len(filtered) == 0 {
			fmt.Fprintf(w, "No discovered models match %q. Run /model list to view all %d session model(s).\n", filter, len(discovered))
			return
		}
		presentSessionModelSelection(a, next, filtered, filter, messages, theme, activeTheme, w, kiReader, calcHistoryTokens)
		return

	case "list", "ls":
		sessionModels := a.SessionModels()
		if len(sessionModels) == 0 {
			fmt.Fprintln(w, "No session models discovered yet. Run /model find to query the active provider API.")
			return
		}
		filter := strings.TrimSpace(strings.Join(parts[2:], " "))
		filtered := filterSessionModels(sessionModels, filter)
		if len(filtered) == 0 {
			fmt.Fprintf(w, "No session models match %q (total discovered: %d).\n", filter, len(sessionModels))
			return
		}
		printSessionModelList(w, next, filtered, filter)
		return

	case "clear":
		a.ClearSessionModels()
		fmt.Fprintln(w, "Cleared discovered session models.")
		return

	case "set":
		newModel := strings.TrimSpace(strings.Join(parts[2:], " "))
		if newModel == "" {
			fmt.Fprintln(w, "Usage: /model set <model_name>")
			return
		}
		applyModelSelection(a, next, newModel, messages, theme, w, kiReader, calcHistoryTokens)
		return
	}

	newModel := strings.TrimSpace(strings.Join(parts[1:], " "))
	if newModel == "" {
		fmt.Fprintln(w, "Usage: /model <model_name> | /model find [filter] | /model list")
		return
	}
	applyModelSelection(a, next, newModel, messages, theme, w, kiReader, calcHistoryTokens)
}

func applyModelSelection(
	a *agent.Agent,
	next *config.Config,
	newModel string,
	messages *[]db.Message,
	theme *style.UITheme,
	w io.Writer,
	kiReader *interceptor.KeyInterceptorReader,
	calcHistoryTokens func() (int, int, bool),
) {
	discovered, fromSession := a.FindSessionModel(newModel)
	if fromSession {
		newModel = discovered.ID
	}

	next.Model = newModel
	next.UpdateActiveProvider()
	if err := a.UpdateConfig(next); err != nil {
		fmt.Fprintf(w, "model update: %v\n", err)
		if !agent.ConfigApplied(err) {
			return
		}
	}
	if a.ConfigPath != "" {
		saveConfigUpdate(a, w)
	}

	metaSuffix := ""
	if fromSession {
		if tags := modelMetaTags(discovered); len(tags) > 0 {
			metaSuffix = " (" + strings.Join(tags, ", ") + ")"
		}
	}

	providerName := next.ActiveProvider
	if providerName != "" {
		fmt.Fprintf(w, "Updated model for provider '%s' to '%s'%s.\n", providerName, newModel, metaSuffix)
	} else {
		fmt.Fprintf(w, "Updated model to '%s'%s.\n", newModel, metaSuffix)
	}

	if theme != nil {
		syncCommandStatus(a, messages, *theme, w, kiReader, calcHistoryTokens, false)
	}
}

// presentSessionModelSelection opens the interactive searchable picker on a TTY,
// or prints the discovered model list directly in non-TTY / scripted environments.
// Returns true if the interactive picker ran.
func presentSessionModelSelection(
	a *agent.Agent,
	next *config.Config,
	models []model.Model,
	filter string,
	messages *[]db.Message,
	theme *style.UITheme,
	activeTheme style.UITheme,
	w io.Writer,
	kiReader *interceptor.KeyInterceptorReader,
	calcHistoryTokens func() (int, int, bool),
) bool {
	if len(models) == 0 {
		return false
	}

	if canOpenModelPicker(kiReader) {
		input, output, cleanup := interactive.GetInteractiveIO(sessionInputReader(kiReader))
		fd := interactive.ResolveTerminalFD(input, output)
		if term.IsTerminal(fd) {
			defer cleanup()

			items := make([]string, len(models))
			initialIdx := 0
			for i, m := range models {
				isCurrent := strings.EqualFold(m.ID, next.Model)
				if isCurrent {
					initialIdx = i
				}
				items[i] = formatModelPickerLabel(m, isCurrent)
			}

			title := fmt.Sprintf("models · %s (%d)", displayProviderName(next.ActiveProvider), len(models))
			if filter != "" {
				title += fmt.Sprintf(" · filter: %s", filter)
			}

			var pickedIdx int
			ui.ShutdownStatusBar(os.Stderr)
			pickErr := interactive.RunAltScreenSession(
				commandContext(a, kiReader),
				input,
				output,
				func(sr *interactive.SessionReader, signals chan os.Signal) error {
					var selErr error
					pickedIdx, selErr = interactive.RunInteractiveSelectWithDefault(sr, signals, output, title, items, initialIdx, activeTheme)
					return selErr
				},
				nil,
			)
			ui.InitStatusBar(os.Stderr)
			ui.RestoreAfterModal(w, a, kiReader)

			if pickErr != nil {
				if !errors.Is(pickErr, interactive.ErrSelectionCancelled) {
					fmt.Fprintf(w, "cannot open model picker: %v\n", pickErr)
				}
				return true
			}
			if pickedIdx >= 0 && pickedIdx < len(models) {
				applyModelSelection(a, next, models[pickedIdx].ID, messages, theme, w, kiReader, calcHistoryTokens)
			}
			return true
		}
		cleanup()
	}

	printSessionModelList(w, next, models, filter)
	return false
}

func canOpenModelPicker(kiReader *interceptor.KeyInterceptorReader) bool {
	if kiReader != nil {
		return true
	}
	return term.IsTerminal(int(os.Stdin.Fd()))
}

func printSessionModelList(w io.Writer, cfg *config.Config, models []model.Model, filter string) {
	providerName := displayProviderName(cfg.ActiveProvider)
	if filter != "" {
		fmt.Fprintf(w, "Session models for %s matching %q (%d):\n", providerName, filter, len(models))
	} else {
		fmt.Fprintf(w, "Session models for %s (%d):\n", providerName, len(models))
	}
	for _, m := range models {
		marker := "  "
		if strings.EqualFold(m.ID, cfg.Model) {
			marker = "➔ "
		}
		tags := modelMetaTags(m)
		if len(tags) > 0 {
			fmt.Fprintf(w, "  %s%s (%s)\n", marker, m.ID, strings.Join(tags, ", "))
		} else {
			fmt.Fprintf(w, "  %s%s\n", marker, m.ID)
		}
	}
	fmt.Fprintln(w, "Use /model <model_name> to switch, or press Tab after /model to autocomplete.")
}

func filterSessionModels(models []model.Model, filter string) []model.Model {
	needle := strings.ToLower(strings.TrimSpace(filter))
	if needle == "" {
		return models
	}
	out := make([]model.Model, 0, len(models))
	for _, m := range models {
		if strings.Contains(strings.ToLower(m.ID), needle) {
			out = append(out, m)
		}
	}
	return out
}

func formatModelPickerLabel(m model.Model, current bool) string {
	parts := []string{m.ID}
	if current {
		parts = append(parts, "(current)")
	}
	if tags := modelMetaTags(m); len(tags) > 0 {
		parts = append(parts, strings.Join(tags, " · "))
	}
	return strings.Join(parts, " · ")
}

func modelMetaTags(m model.Model) []string {
	var tags []string
	if m.ContextWindow > 0 {
		tags = append(tags, formatCompactTokens(m.ContextWindow)+" ctx")
	}
	if m.MaxOutput > 0 {
		tags = append(tags, formatCompactTokens(m.MaxOutput)+" out")
	}
	for _, modality := range m.Input {
		switch strings.ToLower(strings.TrimSpace(modality)) {
		case "image", "vision":
			tags = append(tags, "vision")
		case "audio":
			tags = append(tags, "audio")
		}
	}
	return tags
}

func formatCompactTokens(n int) string {
	if n >= 1_000_000 {
		if n%1_000_000 == 0 {
			return fmt.Sprintf("%dM", n/1_000_000)
		}
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	}
	if n >= 1000 {
		if n%1024 == 0 {
			return fmt.Sprintf("%dk", n/1024)
		}
		if n%1000 == 0 {
			return fmt.Sprintf("%dk", n/1000)
		}
		return fmt.Sprintf("%.1fk", float64(n)/1000)
	}
	return fmt.Sprintf("%d", n)
}

func displayProviderName(name string) string {
	if strings.TrimSpace(name) == "" {
		return "default"
	}
	return name
}
