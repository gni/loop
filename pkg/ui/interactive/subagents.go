package interactive

import (
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"

	"loop/pkg/config"
	domaintool "loop/pkg/domain/tool"
	"loop/pkg/terminal"
	transporthttp "loop/pkg/transport/http"
	"loop/pkg/ui/style"
)

func parseCSVTokens(raw string) []string {
	var out []string
	for part := range strings.SplitSeq(raw, ",") {
		trimmed := strings.TrimSpace(part)
		if trimmed != "" && !slices.Contains(out, trimmed) {
			out = append(out, trimmed)
		}
	}
	return out
}

func cycleChoice(options []string, current string) string {
	for i, opt := range options {
		if strings.EqualFold(opt, current) {
			return options[(i+1)%len(options)]
		}
	}
	if len(options) > 0 {
		return options[0]
	}
	return current
}

// BuildSubagentGlobalItems returns SettingItems for global subagent orchestration
// controls shared by /agent and the /config Agents tab.
func BuildSubagentGlobalItems(cloned *config.Config) []*SettingItem {
	modes := config.SubagentExecutionModes()
	return []*SettingItem{
		{
			ID:          "subagents.enabled",
			Name:        "subagents enabled",
			IsBool:      true,
			Value:       func() string { return strconv.FormatBool(cloned.Subagents.Enabled) },
			Description: "Enable or disable delegated subagent orchestration",
			OnToggle:    func() { cloned.Subagents.Enabled = !cloned.Subagents.Enabled },
		},
		{
			ID:          "subagents.execution_mode",
			Name:        "execution mode",
			Options:     modes,
			Value:       func() string { return cloned.Subagents.ExecutionMode },
			Description: "sequential (Ansible turn-by-turn, one by one) or parallel (concurrent batch like tools)",
			OnToggle:    func() { cloned.Subagents.ExecutionMode = cycleChoice(modes, cloned.Subagents.ExecutionMode) },
			OnEdit: func(newVal string) error {
				mode, err := config.NormalizeSubagentExecutionMode(newVal, false)
				if err != nil {
					return err
				}
				cloned.Subagents.ExecutionMode = mode
				return nil
			},
		},
		{
			ID:          "subagents.max_parallel",
			Name:        "max parallel",
			Value:       func() string { return strconv.Itoa(cloned.Subagents.MaxParallel) },
			Description: "Maximum concurrent subagents when execution_mode is parallel (1 to 32)",
			OnEdit: func(newVal string) error {
				return cloned.SetSubagentValue("subagents.max_parallel", newVal)
			},
		},
		{
			ID:          "subagents.parallel_inference",
			Name:        "parallel inference",
			IsBool:      true,
			Value:       func() string { return strconv.FormatBool(cloned.Subagents.ParallelInference) },
			Description: "Allow concurrent LLM requests on the same endpoint (off = safe for single-slot local llama.cpp; on = cloud APIs / multi-slot)",
			OnToggle:    func() { cloned.Subagents.ParallelInference = !cloned.Subagents.ParallelInference },
		},
		{
			ID:          "subagents.max_depth",
			Name:        "max depth",
			Value:       func() string { return strconv.Itoa(cloned.Subagents.MaxDepth) },
			Description: "Maximum subagent nesting depth (0 disables subagents, 1 allows parent -> child)",
			OnEdit: func(newVal string) error {
				return cloned.SetSubagentValue("subagents.max_depth", newVal)
			},
		},
		{
			ID:          "subagents.default_max_tokens",
			Name:        "default max tokens",
			Value:       func() string { return strconv.Itoa(cloned.Subagents.DefaultMaxTokens) },
			Description: "Default hard cumulative token budget per subagent run (0 = unlimited)",
			OnEdit: func(newVal string) error {
				return cloned.SetSubagentValue("subagents.default_max_tokens", newVal)
			},
		},
		{
			ID:          "subagents.default_max_steps",
			Name:        "default max steps",
			Value:       func() string { return strconv.Itoa(cloned.Subagents.DefaultMaxSteps) },
			Description: "Default maximum reasoning steps per subagent run (1 to 200)",
			OnEdit: func(newVal string) error {
				return cloned.SetSubagentValue("subagents.default_max_steps", newVal)
			},
		},
		{
			ID:          "subagents.default_timeout",
			Name:        "default timeout (s)",
			Value:       func() string { return strconv.Itoa(cloned.Subagents.DefaultTimeout) },
			Description: "Default timeout in seconds for a subagent run",
			OnEdit: func(newVal string) error {
				return cloned.SetSubagentValue("subagents.default_timeout", newVal)
			},
		},
	}
}

// RunInteractiveSubagentsConfig opens the interactive TUI configurator for
// subagent orchestration mode, budgets, and named subagent profiles.
func RunInteractiveSubagentsConfig(
	cfg *config.Config,
	availableSkills []string,
	theme style.UITheme,
	rlInput io.Reader,
	rlOutput io.Writer,
) (*config.Config, error) {
	cloned, err := config.Clone(cfg)
	if err != nil || cloned == nil {
		return nil, fmt.Errorf("subagent configuration is unavailable")
	}
	cloned.Subagents.Normalize()
	before, err := ConfigSnapshot(cloned)
	if err != nil {
		return nil, err
	}

	taskKinds := config.SubagentTaskKinds()
	profileModes := config.ProfileExecutionModes()
	reasoningOpts := []string{"", "off", "low", "medium", "high", "max"}
	providerOpts := []string{""}
	for _, provName := range slices.Sorted(maps.Keys(cloned.Providers)) {
		providerOpts = append(providerOpts, provName)
	}

	isTTY, runErr := WithAltScreenTerminal(rlInput, rlOutput, func() error {
		sr := NewSessionReader(rlInput)
		defer sr.Close()

		sigChan := make(chan os.Signal, 1)
		terminal.NotifyResize(sigChan)
		defer signal.Stop(sigChan)

		itemsProvider := func() []*SettingItem {
			items := BuildSubagentGlobalItems(cloned)
			items = append(items, &SettingItem{
				ID:          "subagent_add_profile",
				Name:        "+ Add new subagent profile",
				Value:       func() string { return fmt.Sprintf("%d saved", len(cloned.Subagents.Profiles)) },
				Description: "Create a reusable subagent profile (task kind, execution mode, token limit, skills, prompt)",
				OnAction: MenuAction(func() error {
					return addSubagentProfileWizard(cloned, availableSkills, sr, sigChan, rlOutput, theme)
				}),
			})

			for _, key := range slices.Sorted(maps.Keys(cloned.Subagents.Profiles)) {
				pName := key
				items = append(items,
					&SettingItem{
						ID:   "prof_hdr_" + pName,
						Name: "profile: " + pName,
						Value: func() string {
							p := cloned.Subagents.Profiles[pName]
							tok := "default tok"
							if p.MaxTokens > 0 {
								tok = fmt.Sprintf("%d tok", p.MaxTokens)
							}
							route := ""
							if p.Provider != "" {
								route = " · @" + p.Provider
							} else if p.Endpoint != "" {
								route = " · " + style.TruncateRunes(transporthttp.RedactURL(p.Endpoint), 28)
							}
							return fmt.Sprintf("%s · %s · %s%s", p.TaskKind, p.ExecutionMode, tok, route)
						},
						Description: fmt.Sprintf("Subagent profile '%s'. Edit fields below or delete.", pName),
						EditValue:   func() string { return cloned.Subagents.Profiles[pName].Description },
						OnEdit: func(newVal string) error {
							p := cloned.Subagents.Profiles[pName]
							p.Description = strings.TrimSpace(newVal)
							cloned.Subagents.Profiles[pName] = p
							return nil
						},
					},
					&SettingItem{
						ID:          "prof_kind_" + pName,
						Name:        "  task kind",
						Options:     taskKinds,
						Value:       func() string { return cloned.Subagents.Profiles[pName].TaskKind },
						Description: "Preset tool scope: research/review (read-only), verify (read+bash), code (full edit/write/bash), custom",
						OnToggle: func() {
							p := cloned.Subagents.Profiles[pName]
							p.TaskKind = cycleChoice(taskKinds, p.TaskKind)
							p.ReadOnly = config.IsReadOnlyTaskKind(p.TaskKind)
							cloned.Subagents.Profiles[pName] = p
						},
						OnEdit: func(newVal string) error {
							kind := config.NormalizeSubagentTaskKind(newVal)
							if !config.IsValidSubagentTaskKind(kind) {
								return fmt.Errorf("invalid task kind %q", newVal)
							}
							p := cloned.Subagents.Profiles[pName]
							p.TaskKind = kind
							p.ReadOnly = config.IsReadOnlyTaskKind(kind)
							cloned.Subagents.Profiles[pName] = p
							return nil
						},
					},
					&SettingItem{
						ID:          "prof_mode_" + pName,
						Name:        "  execution mode",
						Options:     profileModes,
						Value:       func() string { return cloned.Subagents.Profiles[pName].ExecutionMode },
						Description: "inherit global mode, or pin this profile to sequential (Ansible) / parallel",
						OnToggle: func() {
							p := cloned.Subagents.Profiles[pName]
							p.ExecutionMode = cycleChoice(profileModes, p.ExecutionMode)
							cloned.Subagents.Profiles[pName] = p
						},
						OnEdit: func(newVal string) error {
							mode, err := config.NormalizeSubagentExecutionMode(newVal, true)
							if err != nil {
								return err
							}
							p := cloned.Subagents.Profiles[pName]
							p.ExecutionMode = mode
							cloned.Subagents.Profiles[pName] = p
							return nil
						},
					},
					&SettingItem{
						ID:          "prof_ro_" + pName,
						Name:        "  read only",
						IsBool:      true,
						Value:       func() string { return strconv.FormatBool(cloned.Subagents.Profiles[pName].ReadOnly) },
						Description: "Restrict this subagent to read-only inspection tools",
						OnToggle: func() {
							p := cloned.Subagents.Profiles[pName]
							p.ReadOnly = !p.ReadOnly
							cloned.Subagents.Profiles[pName] = p
						},
					},
					&SettingItem{
						ID:   "prof_tokens_" + pName,
						Name: "  max tokens",
						Value: func() string {
							if v := cloned.Subagents.Profiles[pName].MaxTokens; v > 0 {
								return strconv.Itoa(v)
							}
							return "default"
						},
						EditValue:   func() string { return strconv.Itoa(cloned.Subagents.Profiles[pName].MaxTokens) },
						Description: "Hard total token budget for this profile (0 = use global default_max_tokens)",
						OnEdit: func(newVal string) error {
							v, err := strconv.Atoi(strings.TrimSpace(newVal))
							if err != nil || v < 0 {
								return fmt.Errorf("max tokens must be a nonnegative integer")
							}
							p := cloned.Subagents.Profiles[pName]
							p.MaxTokens = v
							cloned.Subagents.Profiles[pName] = p
							return nil
						},
					},
					&SettingItem{
						ID:   "prof_steps_" + pName,
						Name: "  max steps",
						Value: func() string {
							if v := cloned.Subagents.Profiles[pName].MaxSteps; v > 0 {
								return strconv.Itoa(v)
							}
							return "default"
						},
						EditValue:   func() string { return strconv.Itoa(cloned.Subagents.Profiles[pName].MaxSteps) },
						Description: "Maximum reasoning steps for this profile (0 = use global default_max_steps)",
						OnEdit: func(newVal string) error {
							v, err := strconv.Atoi(strings.TrimSpace(newVal))
							if err != nil || v < 0 || v > 200 {
								return fmt.Errorf("max steps must be between 0 and 200")
							}
							p := cloned.Subagents.Profiles[pName]
							p.MaxSteps = v
							cloned.Subagents.Profiles[pName] = p
							return nil
						},
					},
					&SettingItem{
						ID:   "prof_skills_" + pName,
						Name: "  skills",
						Value: func() string {
							s := cloned.Subagents.Profiles[pName].Skills
							if len(s) == 0 {
								return "(none)"
							}
							return strings.Join(s, ", ")
						},
						EditValue: func() string { return strings.Join(cloned.Subagents.Profiles[pName].Skills, ", ") },
						Description: func() string {
							if len(availableSkills) > 0 {
								return "Comma-separated skills to preload. Available: " + strings.Join(availableSkills, ", ")
							}
							return "Comma-separated registered skill names to preload into this subagent"
						}(),
						OnEdit: func(newVal string) error {
							p := cloned.Subagents.Profiles[pName]
							p.Skills = parseCSVTokens(newVal)
							cloned.Subagents.Profiles[pName] = p
							return nil
						},
					},
					&SettingItem{
						ID:   "prof_tools_" + pName,
						Name: "  tools",
						Value: func() string {
							t := cloned.Subagents.Profiles[pName].Tools
							if len(t) == 0 {
								return "(by task kind)"
							}
							return strings.Join(t, ", ")
						},
						EditValue:   func() string { return strings.Join(cloned.Subagents.Profiles[pName].Tools, ", ") },
						Description: "Optional explicit comma-separated tool allowlist (leave empty to use task_kind defaults)",
						OnEdit: func(newVal string) error {
							p := cloned.Subagents.Profiles[pName]
							p.Tools = parseCSVTokens(newVal)
							cloned.Subagents.Profiles[pName] = p
							return nil
						},
					},
					&SettingItem{
						ID:      "prof_provider_" + pName,
						Name:    "  provider",
						Options: providerOpts,
						Value: func() string {
							if pv := cloned.Subagents.Profiles[pName].Provider; pv != "" {
								return pv
							}
							return "(inherit)"
						},
						Description: "Connect this subagent to a saved /provider (inherits its endpoint, API protocol, headers, and key)",
						OnToggle: func() {
							p := cloned.Subagents.Profiles[pName]
							p.Provider = cycleChoice(providerOpts, p.Provider)
							cloned.Subagents.Profiles[pName] = p
						},
					},
					&SettingItem{
						ID:   "prof_endpoint_" + pName,
						Name: "  endpoint",
						Value: func() string {
							if ep := cloned.Subagents.Profiles[pName].Endpoint; ep != "" {
								return transporthttp.RedactURL(ep)
							}
							return "(inherit)"
						},
						EditValue:   func() string { return cloned.Subagents.Profiles[pName].Endpoint },
						Description: "Direct OpenAI-compatible or vLLM endpoint URL for this subagent (e.g. http://host:8000/v1; empty inherits)",
						OnEdit: func(newVal string) error {
							trimmed := strings.TrimSpace(newVal)
							if err := config.ValidateSubagentEndpoint(trimmed); err != nil {
								return err
							}
							p := cloned.Subagents.Profiles[pName]
							p.Endpoint = trimmed
							cloned.Subagents.Profiles[pName] = p
							return nil
						},
					},
					&SettingItem{
						ID:   "prof_apikey_" + pName,
						Name: "  api key",
						Value: func() string {
							if k := cloned.Subagents.Profiles[pName].APIKey; k != "" {
								return MaskAPIKey(k)
							}
							return "(inherit / none)"
						},
						EditValue:   func() string { return cloned.Subagents.Profiles[pName].APIKey },
						Secret:      true,
						SecretMask:  MaskAPIKeyInput,
						Description: "Optional API key or env:$VAR for this subagent's custom endpoint",
						OnEdit: func(newVal string) error {
							p := cloned.Subagents.Profiles[pName]
							p.APIKey = strings.TrimSpace(newVal)
							cloned.Subagents.Profiles[pName] = p
							return nil
						},
					},
					&SettingItem{
						ID:   "prof_model_" + pName,
						Name: "  model",
						Value: func() string {
							if m := cloned.Subagents.Profiles[pName].Model; m != "" {
								return m
							}
							return "(inherit)"
						},
						EditValue:   func() string { return cloned.Subagents.Profiles[pName].Model },
						Description: "Optional model ID override for this subagent (leave empty to inherit parent model)",
						OnEdit: func(newVal string) error {
							p := cloned.Subagents.Profiles[pName]
							p.Model = strings.TrimSpace(newVal)
							cloned.Subagents.Profiles[pName] = p
							return nil
						},
					},
					&SettingItem{
						ID:      "prof_reason_" + pName,
						Name:    "  reasoning effort",
						Options: reasoningOpts,
						Value: func() string {
							if r := cloned.Subagents.Profiles[pName].ReasoningEffort; r != "" {
								return r
							}
							return "(inherit)"
						},
						Description: "Optional reasoning effort override for this subagent",
						OnToggle: func() {
							p := cloned.Subagents.Profiles[pName]
							p.ReasoningEffort = cycleChoice(reasoningOpts, p.ReasoningEffort)
							cloned.Subagents.Profiles[pName] = p
						},
					},
					&SettingItem{
						ID:   "prof_prompt_" + pName,
						Name: "  system prompt",
						Value: func() string {
							pr := strings.TrimSpace(cloned.Subagents.Profiles[pName].SystemPrompt)
							if pr == "" {
								return "(default)"
							}
							return style.TruncateRunes(pr, 40)
						},
						EditValue:   func() string { return cloned.Subagents.Profiles[pName].SystemPrompt },
						Description: "Focused role instructions injected into this subagent's system prompt",
						OnEdit: func(newVal string) error {
							p := cloned.Subagents.Profiles[pName]
							p.SystemPrompt = strings.TrimSpace(newVal)
							cloned.Subagents.Profiles[pName] = p
							return nil
						},
					},
					&SettingItem{
						ID:          "prof_del_" + pName,
						Name:        "  delete profile",
						Value:       func() string { return "[delete]" },
						Description: fmt.Sprintf("Delete subagent profile '%s'", pName),
						OnAction: MenuAction(func() error {
							ans, err := ReadMenuField(sr, sigChan, rlOutput, theme, "Delete subagent profile", "Type yes to remove "+pName, "Confirm", "", nil)
							if err != nil {
								return err
							}
							if strings.EqualFold(strings.TrimSpace(ans), "yes") || strings.EqualFold(strings.TrimSpace(ans), "y") {
								delete(cloned.Subagents.Profiles, pName)
							}
							return nil
						}),
					},
				)
			}
			return items
		}

		extraRender := func(buf *strings.Builder) {
			if len(cloned.Subagents.Profiles) == 0 {
				return
			}
			buf.WriteString("\n  " + style.NewStyle().Foreground(theme.Primary).Bold(true).Render("subagent profiles overview:") + "\n")
			for _, name := range slices.Sorted(maps.Keys(cloned.Subagents.Profiles)) {
				p := cloned.Subagents.Profiles[name]
				nameStyled := style.NewStyle().Foreground(theme.Secondary).Bold(true).Render(fmt.Sprintf("%-14s", style.TruncateRunes(name, 14)))
				route := "inherit"
				if p.Provider != "" {
					route = "@" + p.Provider
				} else if p.Endpoint != "" {
					route = style.TruncateRunes(transporthttp.RedactURL(p.Endpoint), 34)
				}
				modelStr := p.Model
				if modelStr == "" {
					modelStr = "default"
				}
				tokStr := "default"
				if p.MaxTokens > 0 {
					tokStr = fmt.Sprintf("%dtok", p.MaxTokens)
				}
				buf.WriteString(fmt.Sprintf("  ◈ %s  %-8s %-10s %-9s  model: %-16s  endpoint: %s\n",
					nameStyled, p.TaskKind, p.ExecutionMode, tokStr, style.TruncateRunes(modelStr, 16), route))
			}
		}

		return RunSettingsMenuLoop(sr, rlOutput, theme, "subagents orchestration & profiles", itemsProvider, extraRender)
	})
	if !isTTY {
		return nil, fmt.Errorf("interactive subagent menu requires a TTY")
	}
	changed, err := FinalizeConfigModal(before, cloned, runErr)
	if err != nil || !changed {
		return nil, err
	}
	cloned.Subagents.Normalize()
	if err := cloned.ValidateSettings(); err != nil {
		return nil, err
	}
	return cloned, nil
}

func addSubagentProfileWizard(
	cloned *config.Config,
	availableSkills []string,
	sr *SessionReader,
	signals chan os.Signal,
	w io.Writer,
	theme style.UITheme,
) error {
	rawName, err := ReadMenuField(sr, signals, w, theme, "New subagent profile / 1 of 6", "Unique lowercase name (e.g. researcher, reviewer, tester).", "Name", "", func(v string) error {
		slug := domaintool.NormalizeSlug(v, 40)
		if slug == "" {
			return fmt.Errorf("profile name cannot be empty")
		}
		if _, exists := cloned.Subagents.Profiles[slug]; exists {
			return fmt.Errorf("profile %q already exists", slug)
		}
		return nil
	})
	if err != nil {
		return err
	}
	name := domaintool.NormalizeSlug(rawName, 40)

	kinds := config.SubagentTaskKinds()
	kindLabels := []string{
		"research  - read-only exploration (read, grep, find_files, list_directory)",
		"code      - full editing & bash (read, edit, write, grep, find_files, list_directory, bash)",
		"review    - read-only code review / audit",
		"verify    - read + bash verification / tests",
		"custom    - custom tool allowlist",
	}
	kindIdx, err := RunInteractiveSelect(sr, signals, w, "New subagent / 2 of 6 · Task kind ("+name+")", kindLabels, theme)
	if err != nil {
		return err
	}
	kind := kinds[kindIdx]

	modeLabels := []string{
		"inherit    - follow global execution_mode",
		"sequential - Ansible turn-by-turn (never overlaps siblings)",
		"parallel   - concurrent batch when global mode is parallel",
	}
	modeIdx, err := RunInteractiveSelect(sr, signals, w, "New subagent / 3 of 6 · Execution mode ("+name+")", modeLabels, theme)
	if err != nil {
		return err
	}
	mode := config.ProfileExecutionModes()[modeIdx]

	tokStr, err := ReadMenuField(sr, signals, w, theme, "New subagent / 4 of 6 · Token limit ("+name+")", "Hard total token budget for this profile (0 = use default).", "Max tokens", strconv.Itoa(cloned.Subagents.DefaultMaxTokens), func(v string) error {
		n, convErr := strconv.Atoi(strings.TrimSpace(v))
		if convErr != nil || n < 0 {
			return fmt.Errorf("enter a nonnegative integer")
		}
		return nil
	})
	if err != nil {
		return err
	}
	maxTokens, _ := strconv.Atoi(strings.TrimSpace(tokStr))

	providerNames := slices.Sorted(maps.Keys(cloned.Providers))
	endpointHint := "Direct http(s):// URL (e.g. http://gpu2:8000/v1) or saved provider name (Enter to inherit)."
	if len(providerNames) > 0 {
		endpointHint = "http(s):// URL or saved provider (" + strings.Join(providerNames, ", ") + "); Enter to inherit."
	}
	targetRaw, err := ReadMenuField(sr, signals, w, theme, "New subagent / 5 of 6 · Endpoint / Provider ("+name+")", endpointHint, "Endpoint or provider", "", func(v string) error {
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			return nil
		}
		if strings.HasPrefix(trimmed, "http://") || strings.HasPrefix(trimmed, "https://") {
			return config.ValidateSubagentEndpoint(trimmed)
		}
		if _, ok := cloned.Providers[trimmed]; ok {
			return nil
		}
		return fmt.Errorf("enter an http(s):// URL or a saved provider name")
	})
	if err != nil {
		return err
	}
	targetTrimmed := strings.TrimSpace(targetRaw)
	var chosenProvider, chosenEndpoint, chosenModel, chosenAPIKey string
	if strings.HasPrefix(targetTrimmed, "http://") || strings.HasPrefix(targetTrimmed, "https://") {
		chosenEndpoint = targetTrimmed
		modelRaw, err := ReadMenuField(sr, signals, w, theme, "New subagent / Endpoint model ("+name+")", "Model ID for "+transporthttp.RedactURL(chosenEndpoint)+" (optional, Enter to inherit).", "Model", "", nil)
		if err != nil {
			return err
		}
		chosenModel = strings.TrimSpace(modelRaw)
		keyRaw, err := ReadMenuMaskedField(sr, signals, w, theme, "New subagent / Endpoint API key ("+name+")", "API key or env:$VAR for this endpoint (optional, Enter for none).", "API key", "", MaskAPIKeyInput, nil)
		if err != nil {
			return err
		}
		chosenAPIKey = strings.TrimSpace(keyRaw)
	} else if targetTrimmed != "" {
		chosenProvider = targetTrimmed
		modelRaw, err := ReadMenuField(sr, signals, w, theme, "New subagent / Model override ("+name+")", "Optional model override for provider '"+chosenProvider+"' (Enter to use provider default).", "Model", "", nil)
		if err != nil {
			return err
		}
		chosenModel = strings.TrimSpace(modelRaw)
	}

	skillHint := "Comma-separated skills (optional, press Enter to skip)."
	if len(availableSkills) > 0 {
		skillHint = "Available skills: " + strings.Join(availableSkills, ", ")
	}
	skillsRaw, err := ReadMenuField(sr, signals, w, theme, "New subagent / 6 of 6 · Skills & role ("+name+")", skillHint, "Skills (csv)", "", nil)
	if err != nil {
		return err
	}
	promptRaw, err := ReadMenuField(sr, signals, w, theme, "New subagent / Role prompt ("+name+")", "Optional focused instructions for this subagent.", "System prompt", "", nil)
	if err != nil {
		return err
	}

	if cloned.Subagents.Profiles == nil {
		cloned.Subagents.Profiles = make(map[string]config.SubagentProfile)
	}
	cloned.Subagents.Profiles[name] = config.SubagentProfile{
		Name:          name,
		TaskKind:      kind,
		ExecutionMode: mode,
		ReadOnly:      config.IsReadOnlyTaskKind(kind),
		MaxTokens:     maxTokens,
		Provider:      chosenProvider,
		Endpoint:      chosenEndpoint,
		APIKey:        chosenAPIKey,
		Model:         chosenModel,
		Skills:        parseCSVTokens(skillsRaw),
		SystemPrompt:  strings.TrimSpace(promptRaw),
	}
	return nil
}

// RunInteractiveSelectOption opens a standalone alt-screen selector modal and
// returns the selected index.
func RunInteractiveSelectOption(
	title string,
	labels []string,
	initialIdx int,
	theme style.UITheme,
	rlInput io.Reader,
	rlOutput io.Writer,
) (int, error) {
	chosen := -1
	isTTY, runErr := WithAltScreenTerminal(rlInput, rlOutput, func() error {
		sr := NewSessionReader(rlInput)
		defer sr.Close()
		sigChan := make(chan os.Signal, 1)
		terminal.NotifyResize(sigChan)
		defer signal.Stop(sigChan)
		idx, err := RunInteractiveSelectWithDefault(sr, sigChan, rlOutput, title, labels, initialIdx, theme)
		if err != nil {
			return err
		}
		chosen = idx
		return nil
	})
	if !isTTY {
		return -1, fmt.Errorf("interactive selector requires a TTY")
	}
	return chosen, runErr
}

// RunInteractiveAddSubagentProfile launches the guided add-profile wizard directly.
func RunInteractiveAddSubagentProfile(
	cfg *config.Config,
	availableSkills []string,
	theme style.UITheme,
	rlInput io.Reader,
	rlOutput io.Writer,
) (*config.Config, string, error) {
	cloned, err := config.Clone(cfg)
	if err != nil || cloned == nil {
		return nil, "", fmt.Errorf("subagent configuration is unavailable")
	}
	cloned.Subagents.Normalize()
	before := maps.Clone(cloned.Subagents.Profiles)

	isTTY, runErr := WithAltScreenTerminal(rlInput, rlOutput, func() error {
		sr := NewSessionReader(rlInput)
		defer sr.Close()
		sigChan := make(chan os.Signal, 1)
		terminal.NotifyResize(sigChan)
		defer signal.Stop(sigChan)
		return addSubagentProfileWizard(cloned, availableSkills, sr, sigChan, rlOutput, theme)
	})
	if !isTTY {
		return nil, "", fmt.Errorf("interactive subagent wizard requires a TTY")
	}
	if runErr != nil {
		return nil, "", runErr
	}
	cloned.Subagents.Normalize()
	if err := cloned.ValidateSettings(); err != nil {
		return nil, "", err
	}
	created := ""
	for name := range cloned.Subagents.Profiles {
		if _, existed := before[name]; !existed {
			created = name
			break
		}
	}
	return cloned, created, nil
}

// RunInteractiveSubagentEndpoint lets the user pick a subagent profile and
// connect it interactively to a saved /provider, a custom endpoint URL, or inherit.
func RunInteractiveSubagentEndpoint(
	cfg *config.Config,
	initialProfile string,
	theme style.UITheme,
	rlInput io.Reader,
	rlOutput io.Writer,
) (*config.Config, string, error) {
	cloned, err := config.Clone(cfg)
	if err != nil || cloned == nil {
		return nil, "", fmt.Errorf("subagent configuration is unavailable")
	}
	cloned.Subagents.Normalize()
	if len(cloned.Subagents.Profiles) == 0 {
		return nil, "", fmt.Errorf("no saved subagent profiles yet (run /agent or /agent add first)")
	}

	var summary string
	isTTY, runErr := WithAltScreenTerminal(rlInput, rlOutput, func() error {
		sr := NewSessionReader(rlInput)
		defer sr.Close()
		sigChan := make(chan os.Signal, 1)
		terminal.NotifyResize(sigChan)
		defer signal.Stop(sigChan)

		profName := strings.TrimSpace(initialProfile)
		if profName == "" {
			names := slices.Sorted(maps.Keys(cloned.Subagents.Profiles))
			labels := make([]string, len(names))
			for i, name := range names {
				p := cloned.Subagents.Profiles[name]
				route := "inherit"
				if p.Provider != "" {
					route = "@" + p.Provider
				} else if p.Endpoint != "" {
					route = transporthttp.RedactURL(p.Endpoint)
				}
				labels[i] = fmt.Sprintf("%-16s [%s · %s]", name, p.TaskKind, route)
			}
			idx, err := RunInteractiveSelect(sr, sigChan, rlOutput, "Connect subagent endpoint · Select profile", labels, theme)
			if err != nil {
				return err
			}
			profName = names[idx]
		}
		prof, exists := cloned.Subagents.Profiles[profName]
		if !exists {
			return fmt.Errorf("subagent profile %q not found", profName)
		}

		provNames := slices.Sorted(maps.Keys(cloned.Providers))
		type routeChoice struct {
			kind     string
			provider string
		}
		var choices []routeChoice
		var labels []string
		for _, pn := range provNames {
			pv := cloned.Providers[pn]
			modelTag := pv.Model
			if modelTag == "" {
				modelTag = "default"
			}
			choices = append(choices, routeChoice{kind: "provider", provider: pn})
			labels = append(labels, fmt.Sprintf("provider: %-14s (%s · %s)", pn, transporthttp.RedactURL(pv.Endpoint), modelTag))
		}
		choices = append(choices,
			routeChoice{kind: "custom"},
			routeChoice{kind: "clear"},
		)
		labels = append(labels,
			"custom endpoint URL      (vLLM / llama.cpp / OpenAI-compatible http(s)://...)",
			"inherit active endpoint  (reset provider, endpoint, and key override)",
		)

		idx, err := RunInteractiveSelect(sr, sigChan, rlOutput, "Connect '"+profName+"' · Choose endpoint or provider", labels, theme)
		if err != nil {
			return err
		}
		picked := choices[idx]
		switch picked.kind {
		case "clear":
			prof.Provider = ""
			prof.Endpoint = ""
			prof.APIKey = ""
			cloned.Subagents.Profiles[profName] = prof
			summary = fmt.Sprintf("subagent '%s' reset to inherit the active endpoint.", profName)
		case "provider":
			modelRaw, err := ReadMenuField(sr, sigChan, rlOutput, theme, "Connect '"+profName+"' -> "+picked.provider, "Optional model override (leave empty for provider default).", "Model", prof.Model, nil)
			if err != nil {
				return err
			}
			prof.Provider = picked.provider
			prof.Endpoint = ""
			prof.APIKey = ""
			prof.Model = strings.TrimSpace(modelRaw)
			cloned.Subagents.Profiles[profName] = prof
			summary = fmt.Sprintf("subagent '%s' connected to provider '%s'.", profName, prof.Provider)
		case "custom":
			urlRaw, err := ReadMenuField(sr, sigChan, rlOutput, theme, "Connect '"+profName+"' · Endpoint URL", "Enter http:// or https:// endpoint (e.g. http://gpu2:8000/v1).", "Endpoint URL", prof.Endpoint, func(v string) error {
				if strings.TrimSpace(v) == "" {
					return fmt.Errorf("endpoint URL cannot be empty")
				}
				return config.ValidateSubagentEndpoint(v)
			})
			if err != nil {
				return err
			}
			modelRaw, err := ReadMenuField(sr, sigChan, rlOutput, theme, "Connect '"+profName+"' · Model", "Model ID served by this endpoint (optional).", "Model", prof.Model, nil)
			if err != nil {
				return err
			}
			keyRaw, err := ReadMenuMaskedField(sr, sigChan, rlOutput, theme, "Connect '"+profName+"' · API key", "API key or env:$VAR (optional, Enter for none).", "API key", prof.APIKey, MaskAPIKeyInput, nil)
			if err != nil {
				return err
			}
			prof.Provider = ""
			prof.Endpoint = strings.TrimSpace(urlRaw)
			prof.Model = strings.TrimSpace(modelRaw)
			prof.APIKey = strings.TrimSpace(keyRaw)
			cloned.Subagents.Profiles[profName] = prof
			summary = fmt.Sprintf("subagent '%s' connected to endpoint %s.", profName, transporthttp.RedactURL(prof.Endpoint))
		}
		return nil
	})
	if !isTTY {
		return nil, "", fmt.Errorf("interactive endpoint selector requires a TTY")
	}
	if runErr != nil {
		return nil, "", runErr
	}
	cloned.Subagents.Normalize()
	if err := cloned.ValidateSettings(); err != nil {
		return nil, "", err
	}
	return cloned, summary, nil
}
