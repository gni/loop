package commands

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"golang.org/x/term"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/domain/model"
	transporthttp "github.com/gni/loop/pkg/transport/http"
	"github.com/gni/loop/pkg/ui"
	"github.com/gni/loop/pkg/ui/interactive"
	"github.com/gni/loop/pkg/ui/interceptor"
	"github.com/gni/loop/pkg/ui/style"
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
		redactedEndpoint := style.SanitizeSingleLine(transporthttp.RedactURL(next.Endpoint))
		if len(discovered) == 0 {
			fmt.Fprintf(w, "No models returned by provider '%s' (%s).\n", style.SanitizeSingleLine(providerName), redactedEndpoint)
			return
		}
		fmt.Fprintf(w, "Found %d model(s) on %s (%s) and enabled them for this session.\n", len(discovered), style.SanitizeSingleLine(providerName), redactedEndpoint)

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

	case "price", "pricing", "cost":
		handleModelPriceCommand(a, parts[2:], messages, theme, w, kiReader, calcHistoryTokens)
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
		if tags := ui.ModelMetaTags(discovered); len(tags) > 0 {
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
		tags := ui.ModelMetaTags(m)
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
	if tags := ui.ModelMetaTags(m); len(tags) > 0 {
		parts = append(parts, strings.Join(tags, " · "))
	}
	return strings.Join(parts, " · ")
}

func displayProviderName(name string) string {
	if strings.TrimSpace(name) == "" {
		return "default"
	}
	return name
}

// PricingCandidateModels returns provider-scoped and bare model identifiers
// seen in config, active session history, and subagent runs for pricing setup.
func PricingCandidateModels(a *agent.Agent, cfg *config.Config, messages *[]db.Message) []string {
	var out []string
	seen := make(map[string]bool)
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" || seen[strings.ToLower(id)] {
			return
		}
		seen[strings.ToLower(id)] = true
		out = append(out, id)
	}
	if cfg != nil {
		if cfg.Model != "" {
			if cfg.ActiveProvider != "" {
				add(config.ModelPricingKey(cfg.ActiveProvider, cfg.Model))
			}
			add(cfg.Model)
		}
		for _, m := range cfg.Models() {
			if m.Provider != "" {
				add(config.ModelPricingKey(m.Provider, m.ID))
			}
			add(m.ID)
		}
		for _, p := range cfg.Subagents.Profiles {
			if p.Model != "" {
				if p.Provider != "" {
					add(config.ModelPricingKey(p.Provider, p.Model))
				}
				add(p.Model)
			}
		}
	}
	if a != nil {
		for _, m := range a.SessionModels() {
			if m.Provider != "" {
				add(config.ModelPricingKey(m.Provider, m.ID))
			}
			add(m.ID)
		}
		for _, r := range a.SubagentRuns() {
			if r.Model != "" {
				if r.Provider != "" {
					add(config.ModelPricingKey(r.Provider, r.Model))
				}
				add(r.Model)
			}
		}
	}
	if messages != nil {
		if a != nil {
			a.MessagesMu.RLock()
		}
		snapshot := slices.Clone(*messages)
		if a != nil {
			a.MessagesMu.RUnlock()
		}
		for _, m := range snapshot {
			if m.Model != "" {
				if m.Provider != "" {
					add(config.ModelPricingKey(m.Provider, m.Model))
				}
				add(m.Model)
			}
		}
	}
	return out
}

func handleModelPriceCommand(
	a *agent.Agent,
	args []string,
	messages *[]db.Message,
	theme *style.UITheme,
	w io.Writer,
	kiReader *interceptor.KeyInterceptorReader,
	calcHistoryTokens func() (int, int, bool),
) {
	if a == nil {
		return
	}
	activeTheme := style.ResolveConfiguredTheme("", "")
	if theme != nil {
		activeTheme = *theme
	}
	applyAndSave := func(next *config.Config) bool {
		if err := a.UpdateConfig(next); err != nil {
			fmt.Fprintf(w, "model price update failed: %v\n", err)
			return false
		}
		saveErr := saveConfigUpdate(a, w)
		syncCommandStatus(a, messages, activeTheme, os.Stderr, kiReader, calcHistoryTokens, false)
		return saveErr == nil
	}

	next, err := a.Configuration()
	if err != nil {
		fmt.Fprintln(w, err)
		return
	}

	if len(args) == 0 {
		var updatedCfg *config.Config
		menuErr := runCommandModal(kiReader, func(input io.Reader, output io.Writer) error {
			var runErr error
			updatedCfg, runErr = interactive.RunInteractiveModelPricing(next, PricingCandidateModels(a, next, messages), activeTheme, input, output)
			return runErr
		})
		if errors.Is(menuErr, interactive.ErrSelectionCancelled) {
			ui.ShowTransientHint(w, a, kiReader, activeTheme, "Pricing changes discarded (Esc saves)")
			ui.RestoreAfterModal(w, a, kiReader)
			return
		}
		ui.RestoreAfterModal(w, a, kiReader)
		if menuErr == nil && updatedCfg != nil {
			if applyAndSave(updatedCfg) {
				fmt.Fprintf(w, "model pricing saved (%d model(s) configured).\n", len(updatedCfg.ModelPricing))
			}
		} else if menuErr != nil {
			fmt.Fprintf(w, "model pricing menu error: %v\n", menuErr)
		}
		return
	}

	sub := strings.ToLower(strings.TrimSpace(args[0]))
	switch sub {
	case "currency":
		if len(args) < 2 {
			fmt.Fprintf(w, "currency: %s (use /price currency $|€|£|¥|<code|eur|usd>)\n", config.NormalizeCurrency(next.Currency))
			return
		}
		next.Currency = config.NormalizeCurrency(args[1])
		if applyAndSave(next) {
			fmt.Fprintf(w, "currency set to %s.\n", next.Currency)
		}
		return

	case "list", "ls", "show":
		if len(next.ModelPricing) == 0 {
			fmt.Fprintf(w, "no model prices configured yet (currency: %s). run /price (interactive) or /price <in> <out>.\n", config.NormalizeCurrency(next.Currency))
			return
		}
		fmt.Fprintf(w, "configured model prices (%s per 1M tokens):\n", config.NormalizeCurrency(next.Currency))
		for _, id := range slices.Sorted(maps.Keys(next.ModelPricing)) {
			fmt.Fprintf(w, "  - %-28s %s\n", id, config.FormatPricingSummaryIn(next.Currency, next.ModelPricing[id]))
		}
		return

	case "remove", "delete", "rm", "clear":
		target := strings.TrimSpace(strings.Join(args[1:], " "))
		if target == "" {
			if len(next.ModelPricing) == 0 {
				fmt.Fprintln(w, "no model prices configured to remove.")
				return
			}
			ids := slices.Sorted(maps.Keys(next.ModelPricing))
			labels := make([]string, len(ids))
			for i, id := range ids {
				labels[i] = fmt.Sprintf("%-28s %s", id, config.FormatPricingSummaryIn(next.Currency, next.ModelPricing[id]))
			}
			var chosen int
			selErr := runCommandModal(kiReader, func(input io.Reader, output io.Writer) error {
				var err error
				chosen, err = interactive.RunInteractiveSelectOption("Remove model price", labels, 0, activeTheme, input, output)
				return err
			})
			ui.RestoreAfterModal(w, a, kiReader)
			if selErr != nil {
				if !errors.Is(selErr, interactive.ErrSelectionCancelled) {
					fmt.Fprintf(w, "remove model price menu failed: %v\n", selErr)
				}
				return
			}
			if chosen < 0 || chosen >= len(ids) {
				return
			}
			target = ids[chosen]
		}
		if !next.RemoveModelPricing(target) {
			fmt.Fprintf(w, "no configured price found for %q.\n", target)
			return
		}
		if applyAndSave(next) {
			fmt.Fprintf(w, "removed pricing for '%s'.\n", target)
		}
		return
	}

	// Shorthand: /price <in> <out> [cache_read] [cache_write] scopes to active provider:model.
	// Full form: /price <provider:model|model> <in> <out> [cache_read] [cache_write].
	modelID := ""
	rateArgs := args
	if _, err := config.ParsePriceValue(args[0]); err == nil {
		activeModel := strings.TrimSpace(next.Model)
		if activeModel == "" {
			fmt.Fprintln(w, "no active model set; specify a key: /price <provider:model|model> <in> <out> [cache_read] [cache_write]")
			return
		}
		modelID = config.ModelPricingKey(next.ActiveProvider, activeModel)
	} else {
		modelID = strings.TrimSpace(args[0])
		rateArgs = args[1:]
	}
	if len(rateArgs) < 2 {
		fmt.Fprintln(w, "usage: /price [<provider:model|model>] <input/1M> <output/1M> [cache_read/1M] [cache_write/1M] | currency <symbol|code> | list | remove [key]")
		return
	}
	inPrice, err := config.ParsePriceValue(rateArgs[0])
	if err != nil {
		fmt.Fprintln(w, err)
		return
	}
	outPrice, err := config.ParsePriceValue(rateArgs[1])
	if err != nil {
		fmt.Fprintln(w, err)
		return
	}
	pricing := model.Pricing{Input: inPrice, Output: outPrice}
	if len(rateArgs) >= 3 {
		cr, err := config.ParsePriceValue(rateArgs[2])
		if err != nil {
			fmt.Fprintln(w, err)
			return
		}
		pricing.CacheRead = &cr
	}
	if len(rateArgs) >= 4 {
		cw, err := config.ParsePriceValue(rateArgs[3])
		if err != nil {
			fmt.Fprintln(w, err)
			return
		}
		pricing.CacheWrite = &cw
	}
	if err := next.SetModelPricing(modelID, pricing); err != nil {
		fmt.Fprintln(w, err)
		return
	}
	if applyAndSave(next) {
		fmt.Fprintf(w, "saved price for '%s': %s\n", modelID, config.FormatPricingSummaryIn(next.Currency, pricing))
		var msgs []db.Message
		if messages != nil {
			msgs = *messages
		}
		if cost, known := a.CalculateSessionCost(msgs); known && cost > 0 {
			fmt.Fprintf(w, "current session estimated cost: %s\n", config.FormatMoney(next.Currency, cost, 4))
		}
	}
}
