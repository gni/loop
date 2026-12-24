package ui

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/db"
	transporthttp "github.com/gni/loop/pkg/transport/http"
	"github.com/gni/loop/pkg/ui/interactive"
	"github.com/gni/loop/pkg/ui/interceptor"
	"github.com/gni/loop/pkg/ui/style"
)

func commitProviderConfig(a *agent.Agent, next *config.Config) error {
	if a == nil || next == nil {
		return fmt.Errorf("provider configuration is unavailable")
	}
	if next.ActiveProvider == "" {
		if _, ok := next.Providers["default"]; ok {
			next.ActiveProvider = "default"
		}
	}
	if next.ActiveProvider != "" {
		if err := next.ActivateProvider(next.ActiveProvider); err != nil {
			return err
		}
	}
	applyErr := a.UpdateConfig(next)
	if !agent.ConfigApplied(applyErr) {
		return applyErr
	}
	if err := a.SaveConfig(); err != nil {
		return &agent.ConfigApplyError{Err: errors.Join(applyErr, fmt.Errorf("provider could not save: %w", err))}
	}
	return applyErr
}

func HandleProviderCommand(
	a *agent.Agent,
	parts []string,
	messages *[]db.Message,
	theme UITheme,
	w io.Writer,
	kiReader *interceptor.KeyInterceptorReader,
) {
	calcHistoryTokens := func() (int, int, bool) {
		var msgs []db.Message
		if messages != nil {
			msgs = *messages
		}
		return interceptor.CalculateActiveTokenUsage(a, msgs, interceptor.ActiveToolAllowlist(kiReader))
	}

	syncStatus := func() {
		var msgs []db.Message
		if messages != nil {
			msgs = *messages
		}
		cost, known := a.CalculateSessionCost(msgs)
		UpdateSessionCost(cost, known)
		syncAgentStatus(a, theme, calcHistoryTokens)
	}

	applyMutation := func(mutate func(next *config.Config) bool) bool {
		next, err := a.Configuration()
		if err != nil {
			fmt.Fprintf(w, "error: %v\n", err)
			return false
		}
		if !mutate(next) {
			return false
		}
		if err := commitProviderConfig(a, next); err != nil {
			fmt.Fprintf(w, "error: %v\n", err)
			return agent.ConfigApplied(err)
		}
		return true
	}

	switchProvider := func(name string, modelOverride string) {
		resolvedName := name
		if !applyMutation(func(next *config.Config) bool {
			if resolvedName == "none" {
				if _, ok := next.Providers["default"]; ok {
					resolvedName = "default"
				} else {
					resolvedName = ""
				}
			}
			if resolvedName != "" {
				if err := next.ActivateProvider(resolvedName); err != nil {
					fmt.Fprintf(w, "error: %v\n", err)
					return false
				}
			} else {
				next.ActiveProvider = ""
			}
			if modelOverride != "" {
				next.Model = modelOverride
				next.UpdateActiveProvider()
			}
			return true
		}) {
			return
		}
		if cur, err := a.Configuration(); err == nil && cur != nil {
			printProviderSwitchMessage(w, resolvedName, cur.Endpoint, cur.Model)
		}
		syncStatus()
	}

	if len(parts) < 2 {
		cur, err := a.Configuration()
		if err != nil {
			fmt.Fprintf(w, "error: %v\n", err)
			return
		}
		var inputReader io.Reader
		if kiReader != nil {
			inputReader = kiReader
		}
		var newConfig *config.Config
		var errInteractive error
		func() {
			input, output, cleanup := interactive.GetInteractiveIO(inputReader)
			defer cleanup()
			ShutdownStatusBar(os.Stderr)
			newConfig, errInteractive = interactive.RunInteractiveProviderConfig(cur, theme, input, output, a.ConfigPath)
			InitStatusBar(os.Stderr)
		}()
		updated := false
		if errInteractive == nil && newConfig != nil {
			if err := commitProviderConfig(a, newConfig); err != nil {
				fmt.Fprintf(w, "error: %v\n", err)
				updated = agent.ConfigApplied(err)
			} else {
				updated = true
			}
		} else if errInteractive != nil {
			if errors.Is(errInteractive, interactive.ErrSelectionCancelled) {
				ShowTransientHint(w, a, kiReader, theme, "Provider changes discarded (Esc saves)")
			} else {
				fmt.Fprintf(w, "error: provider configuration failed: %v\n", errInteractive)
			}
		}

		RestoreAfterModal(w, a, kiReader)
		if updated {
			syncStatus()
		}
		return
	}

	sub := strings.ToLower(parts[1])
	switch sub {
	case "list":
		cur, err := a.Configuration()
		if err != nil {
			fmt.Fprintf(w, "error: %v\n", err)
			return
		}
		listProviders(w, cur, theme)
	case "add":
		if len(parts) < 4 {
			fmt.Fprintln(w, "usage: /provider add <name> <endpoint> [api_key] [model]")
			return
		}
		name, endpoint := parts[2], parts[3]
		var apiKey, model string
		if len(parts) > 4 {
			apiKey = parts[4]
		}
		if len(parts) > 5 {
			model = strings.Join(parts[5:], " ")
		}
		if applyMutation(func(next *config.Config) bool {
			if next.Providers == nil {
				next.Providers = make(map[string]config.ProviderConfig)
			}
			next.Providers[name] = config.ProviderConfig{
				Name:     name,
				Endpoint: endpoint,
				APIKey:   apiKey,
				Model:    model,
			}
			return true
		}) {
			fmt.Fprintf(w, "Provider '%s' added successfully. To use it, run: /provider select %s (or /provider %s)\n", name, name, name)
		}
	case "select", "use":
		if len(parts) < 3 {
			fmt.Fprintln(w, "usage: /provider select <name>")
			return
		}
		switchProvider(parts[2], "")
	case "model":
		if len(parts) < 3 {
			fmt.Fprintln(w, "usage: /provider model <model>")
			return
		}
		model := strings.Join(parts[2:], " ")
		if applyMutation(func(next *config.Config) bool {
			next.Model = model
			next.UpdateActiveProvider()
			return true
		}) {
			activeProvider := ""
			if cur, err := a.Configuration(); err == nil && cur != nil {
				activeProvider = cur.ActiveProvider
			}
			if activeProvider != "" {
				fmt.Fprintf(w, "Updated model for provider '%s' to '%s'.\n", activeProvider, model)
			} else {
				fmt.Fprintf(w, "Updated model to '%s'.\n", model)
			}
			syncStatus()
		}
	case "timeout":
		if len(parts) < 3 {
			fmt.Fprintln(w, "usage: /provider timeout <seconds>")
			return
		}
		sec, err := strconv.Atoi(parts[2])
		if err != nil || sec < 0 {
			fmt.Fprintln(w, "error: timeout must be a non-negative integer")
			return
		}
		if applyMutation(func(next *config.Config) bool {
			next.Timeout = sec
			next.UpdateActiveProvider()
			return true
		}) {
			activeProvider := ""
			if cur, err := a.Configuration(); err == nil && cur != nil {
				activeProvider = cur.ActiveProvider
			}
			if activeProvider != "" {
				fmt.Fprintf(w, "Updated timeout for provider '%s' to %ds.\n", activeProvider, sec)
			} else {
				fmt.Fprintf(w, "Updated default timeout to %ds.\n", sec)
			}
			syncStatus()
		}
	case "remove", "delete":
		if len(parts) < 3 {
			fmt.Fprintln(w, "usage: /provider remove <name>")
			return
		}
		name := parts[2]
		if applyMutation(func(next *config.Config) bool {
			if _, ok := next.Providers[name]; !ok {
				fmt.Fprintf(w, "error: provider '%s' not found.\n", name)
				return false
			}
			delete(next.Providers, name)
			if next.ActiveProvider == name {
				next.ActiveProvider = ""
				if name != "default" {
					if _, ok := next.Providers["default"]; ok {
						next.ActiveProvider = "default"
					}
				}
			}
			return true
		}) {
			fmt.Fprintf(w, "Provider '%s' removed.\n", name)
			syncStatus()
		}
	default:
		cur, err := a.Configuration()
		if err == nil && cur != nil {
			if _, ok := cur.Providers[sub]; ok || sub == "default" || sub == "none" {
				var modelOverride string
				if len(parts) > 2 {
					modelOverride = strings.Join(parts[2:], " ")
				}
				switchProvider(sub, modelOverride)
				return
			}
		}
		fmt.Fprintf(w, "unknown subcommand or provider '%s'.\n", sub)
		printProviderHelp(w, theme)
	}
}

func listProviders(w io.Writer, cfg *config.Config, theme UITheme) {
	if len(cfg.Providers) == 0 {
		fmt.Fprintln(w, "No custom endpoint providers configured.")
		return
	}

	fmt.Fprintln(w, style.NewStyle().Foreground(theme.Primary).Bold(true).Render("Configured Endpoint Providers:"))

	keys := make([]string, 0, len(cfg.Providers))
	for k := range cfg.Providers {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	activeMarker := style.NewStyle().Foreground(theme.Success).Render("➔ ")
	nameStyle := style.NewStyle().Foreground(theme.Secondary).Bold(true)

	for _, name := range keys {
		item := cfg.Providers[name]
		marker := "  "
		if name == cfg.ActiveProvider {
			marker = activeMarker
		}

		apiKeyDisplay := "none"
		if strings.TrimSpace(item.APIKey) != "" {
			apiKeyDisplay = interactive.MaskAPIKey(item.APIKey)
		}
		timeoutDisplay := ""
		if item.Timeout > 0 {
			timeoutDisplay = fmt.Sprintf(" | Timeout: %ds", item.Timeout)
		}

		fmt.Fprintf(w, " %s %-12s : URL: %s | Model: %s | API Key: %s%s\n",
			marker,
			nameStyle.Render(style.SanitizeSingleLine(name)),
			style.SanitizeSingleLine(transporthttp.RedactURL(item.Endpoint)),
			style.SanitizeSingleLine(item.Model),
			apiKeyDisplay,
			timeoutDisplay,
		)
	}
	if cfg.ActiveProvider == "" {
		defaultTimeoutDisplay := ""
		if cfg.Timeout > 0 {
			defaultTimeoutDisplay = fmt.Sprintf(" | Timeout: %ds", cfg.Timeout)
		}
		fmt.Fprintf(w, " %s %-12s : URL: %s | Model: %s%s | (Currently active default settings)\n",
			activeMarker,
			nameStyle.Render("default"),
			style.SanitizeSingleLine(transporthttp.RedactURL(cfg.Endpoint)),
			style.SanitizeSingleLine(cfg.Model),
			defaultTimeoutDisplay,
		)
	}
}

func printProviderHelp(w io.Writer, theme UITheme) {
	fmt.Fprintln(w)
	fmt.Fprintln(w, style.NewStyle().Foreground(theme.Primary).Bold(true).Render("Usage:"))
	fmt.Fprintln(w, "  /provider                                  Open interactive provider configuration menu")
	fmt.Fprintln(w, "  /provider <name> [model]                   Directly switch active provider (or /p <name>)")
	fmt.Fprintln(w, "  /provider list                             List configured providers")
	fmt.Fprintln(w, "  /provider add <name> <url> [key] [model]   Add a new provider profile")
	fmt.Fprintln(w, "  /provider select <name>                    Select active provider (use 'default' to reset)")
	fmt.Fprintln(w, "  /provider model <model>                    Set model for currently active provider")
	fmt.Fprintln(w, "  /provider timeout <seconds>                Set timeout for currently active provider")
	fmt.Fprintln(w, "  /provider remove <name>                    Remove a provider profile")
}

func printProviderSwitchMessage(w io.Writer, name, endpoint, model string) {
	if name == "" || name == "default" {
		fmt.Fprintln(w, "Switched to default endpoint settings.")
	} else {
		fmt.Fprintf(w, "Switched active provider to '%s' (Endpoint: %s, Model: %s).\n",
			style.SanitizeSingleLine(name),
			style.SanitizeSingleLine(transporthttp.RedactURL(endpoint)),
			style.SanitizeSingleLine(model))
	}
}
