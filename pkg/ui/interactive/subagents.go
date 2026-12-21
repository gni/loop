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

	"github.com/gni/loop/pkg/config"
	domaintool "github.com/gni/loop/pkg/domain/tool"
	"github.com/gni/loop/pkg/terminal"
	transporthttp "github.com/gni/loop/pkg/transport/http"
	"github.com/gni/loop/pkg/ui/style"
)

func parseCSVTokens(raw string) []string {
	var out []string
	for _, trimmed := range config.ParseToolList(raw) {
		if !slices.Contains(out, trimmed) {
			out = append(out, trimmed)
		}
	}
	return out
}

// CycleOption advances current to the next element in options (case-insensitive).
func CycleOption(options []string, current string) string {
	if len(options) == 0 {
		return current
	}
	idx := -1
	for i, opt := range options {
		if strings.EqualFold(opt, current) {
			idx = i
			break
		}
	}
	return options[(idx+1)%len(options)]
}

func subagentBoolItem(id, name, desc string, val *bool) *SettingItem {
	return &SettingItem{
		ID:          id,
		Name:        name,
		IsBool:      true,
		Value:       func() string { return strconv.FormatBool(*val) },
		Description: desc,
		OnToggle:    func() { *val = !*val },
	}
}

func subagentIntItem(cloned *config.Config, id, name, desc string, val *int) *SettingItem {
	return &SettingItem{
		ID:          id,
		Name:        name,
		Value:       func() string { return strconv.Itoa(*val) },
		Description: desc,
		OnEdit:      func(newVal string) error { return cloned.SetSubagentValue(id, newVal) },
	}
}

func updateProfile(cloned *config.Config, name string, fn func(*config.SubagentProfile)) {
	p := cloned.Subagents.Profiles[name]
	fn(&p)
	cloned.Subagents.Profiles[name] = p
}

func profileTextItem(cloned *config.Config, pName, id, name, desc, empty string, get func(config.SubagentProfile) string, set func(*config.SubagentProfile, string) error, format func(string) string) *SettingItem {
	return &SettingItem{
		ID:   id + pName,
		Name: name,
		Value: func() string {
			v := get(cloned.Subagents.Profiles[pName])
			if v == "" {
				return empty
			}
			if format != nil {
				return format(v)
			}
			return v
		},
		EditValue:   func() string { return get(cloned.Subagents.Profiles[pName]) },
		Description: desc,
		OnEdit: func(newVal string) error {
			p := cloned.Subagents.Profiles[pName]
			if err := set(&p, strings.TrimSpace(newVal)); err != nil {
				return err
			}
			cloned.Subagents.Profiles[pName] = p
			return nil
		},
	}
}

func profileCSVItem(cloned *config.Config, pName, id, name, desc, empty string, field func(*config.SubagentProfile) *[]string) *SettingItem {
	return &SettingItem{
		ID:   id + pName,
		Name: name,
		Value: func() string {
			p := cloned.Subagents.Profiles[pName]
			s := *field(&p)
			if len(s) == 0 {
				return empty
			}
			return strings.Join(s, ", ")
		},
		EditValue: func() string {
			p := cloned.Subagents.Profiles[pName]
			return strings.Join(*field(&p), ", ")
		},
		Description: desc,
		OnEdit: func(newVal string) error {
			updateProfile(cloned, pName, func(p *config.SubagentProfile) { *field(p) = parseCSVTokens(newVal) })
			return nil
		},
	}
}

func profileIntItem(cloned *config.Config, pName, id, name, desc string, maxVal int, field func(*config.SubagentProfile) *int) *SettingItem {
	return &SettingItem{
		ID:   id + pName,
		Name: name,
		Value: func() string {
			p := cloned.Subagents.Profiles[pName]
			if v := *field(&p); v > 0 {
				return strconv.Itoa(v)
			}
			return "default"
		},
		EditValue: func() string {
			p := cloned.Subagents.Profiles[pName]
			return strconv.Itoa(*field(&p))
		},
		Description: desc,
		OnEdit: func(newVal string) error {
			v, err := strconv.Atoi(strings.TrimSpace(newVal))
			if err != nil || v < 0 || (maxVal > 0 && v > maxVal) {
				if maxVal > 0 {
					return fmt.Errorf("%s must be between 0 and %d", strings.TrimSpace(name), maxVal)
				}
				return fmt.Errorf("%s must be a nonnegative integer", strings.TrimSpace(name))
			}
			updateProfile(cloned, pName, func(p *config.SubagentProfile) { *field(p) = v })
			return nil
		},
	}
}

func profileOptItem(cloned *config.Config, pName, id, name, desc, empty string, options []string, field func(*config.SubagentProfile) *string) *SettingItem {
	return &SettingItem{
		ID:      id + pName,
		Name:    name,
		Options: options,
		Value: func() string {
			p := cloned.Subagents.Profiles[pName]
			if v := *field(&p); v != "" {
				return v
			}
			return empty
		},
		Description: desc,
		OnToggle: func() {
			updateProfile(cloned, pName, func(p *config.SubagentProfile) { *field(p) = CycleOption(options, *field(p)) })
		},
	}
}

// BuildSubagentGlobalItems returns SettingItems for global subagent orchestration
// controls shared by /agent and the /config Agents tab.
func BuildSubagentGlobalItems(cloned *config.Config) []*SettingItem {
	modes := config.SubagentExecutionModes()
	return []*SettingItem{
		subagentBoolItem("subagents.enabled", "subagents enabled", "Enable or disable delegated subagent orchestration", &cloned.Subagents.Enabled),
		{
			ID:          "subagents.execution_mode",
			Name:        "execution mode",
			Options:     modes,
			Value:       func() string { return cloned.Subagents.ExecutionMode },
			Description: "sequential (Ansible turn-by-turn, one by one) or parallel (concurrent batch like tools)",
			OnToggle:    func() { cloned.Subagents.ExecutionMode = CycleOption(modes, cloned.Subagents.ExecutionMode) },
			OnEdit: func(newVal string) error {
				mode, err := config.NormalizeSubagentExecutionMode(newVal, false)
				if err != nil {
					return err
				}
				cloned.Subagents.ExecutionMode = mode
				return nil
			},
		},
		subagentIntItem(cloned, "subagents.max_parallel", "max parallel", "Maximum concurrent subagents when execution_mode is parallel (1 to 32)", &cloned.Subagents.MaxParallel),
		subagentBoolItem("subagents.parallel_inference", "parallel inference", "Allow concurrent LLM requests on the same endpoint (off = safe for single-slot local llama.cpp; on = cloud APIs / multi-slot)", &cloned.Subagents.ParallelInference),
		subagentIntItem(cloned, "subagents.max_depth", "max depth", "Maximum subagent nesting depth (0 disables subagents, 1 allows parent -> child)", &cloned.Subagents.MaxDepth),
		subagentIntItem(cloned, "subagents.default_max_tokens", "default max tokens", "Default hard cumulative token budget per subagent run (0 = unlimited)", &cloned.Subagents.DefaultMaxTokens),
		subagentIntItem(cloned, "subagents.default_max_steps", "default max steps", "Default maximum reasoning steps per subagent run (1 to 200)", &cloned.Subagents.DefaultMaxSteps),
		subagentIntItem(cloned, "subagents.default_timeout", "default timeout (s)", "Default timeout in seconds for a subagent run", &cloned.Subagents.DefaultTimeout),
	}
}

// BuildSubagentProfileItems builds interactive items to switch the active main
// agent profile, create new profiles, and edit or delete saved profiles.
// Shared by /agent and the /config Agents tab.
func BuildSubagentProfileItems(
	cloned *config.Config,
	availableSkills []string,
	sr *SessionReader,
	sigChan chan os.Signal,
	rlOutput io.Writer,
	theme style.UITheme,
) []*SettingItem {
	taskKinds := config.SubagentTaskKinds()
	profileModes := config.ProfileExecutionModes()
	reasoningOpts := []string{"", "off", "low", "medium", "high", "max"}
	providerOpts := []string{""}
	for _, provName := range slices.Sorted(maps.Keys(cloned.Providers)) {
		providerOpts = append(providerOpts, provName)
	}
	profileNames := slices.Sorted(maps.Keys(cloned.Subagents.Profiles))
	switchOpts := append([]string{"default"}, profileNames...)
	skillsDesc := "Comma-separated registered skill names to preload into this agent"
	if len(availableSkills) > 0 {
		skillsDesc = "Comma-separated skills to preload. Available: " + strings.Join(availableSkills, ", ")
	}

	items := []*SettingItem{
		{
			ID:      "subagent_active_profile",
			Name:    "active agent profile",
			Options: switchOpts,
			Value: func() string {
				if cloned.Subagents.ActiveProfile == "" {
					return "default"
				}
				return cloned.Subagents.ActiveProfile
			},
			Description: "Switch the active main agent profile (applies its prompt, tools, skills, and any pinned provider/model/effort)",
			OnToggle: func() {
				cur := cloned.Subagents.ActiveProfile
				if cur == "" {
					cur = "default"
				}
				next := CycleOption(switchOpts, cur)
				_ = cloned.ApplyAgentProfile(next)
			},
			OnEdit: func(newVal string) error {
				return cloned.ApplyAgentProfile(newVal)
			},
		},
		{
			ID:          "subagent_add_profile",
			Name:        "+ Add new agent profile",
			Value:       func() string { return fmt.Sprintf("%d saved", len(cloned.Subagents.Profiles)) },
			Description: "Create a reusable agent/subagent profile (task kind, execution mode, token limit, skills, prompt)",
			OnAction: MenuAction(func() error {
				return addSubagentProfileWizard(cloned, availableSkills, sr, sigChan, rlOutput, theme)
			}),
		},
	}

	for _, key := range profileNames {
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
					prefix := ""
					if cloned.Subagents.ActiveProfile == pName {
						prefix = "➔ ACTIVE · "
					}
					return fmt.Sprintf("%s%s · %s · %s%s", prefix, p.TaskKind, p.ExecutionMode, tok, route)
				},
				Description: fmt.Sprintf("Agent profile '%s'. Edit fields below, activate, or delete.", pName),
				EditValue:   func() string { return cloned.Subagents.Profiles[pName].Description },
				OnEdit: func(newVal string) error {
					p := cloned.Subagents.Profiles[pName]
					p.Description = strings.TrimSpace(newVal)
					cloned.Subagents.Profiles[pName] = p
					return nil
				},
			},
			&SettingItem{
				ID:   "prof_activate_" + pName,
				Name: "  active",
				Value: func() string {
					if cloned.Subagents.ActiveProfile == pName {
						return "➔ ACTIVE (click to reset to default)"
					}
					return "[switch to this agent]"
				},
				Description: fmt.Sprintf("Switch main agent to '%s' (or back to default if already active)", pName),
				OnAction: MenuAction(func() error {
					if cloned.Subagents.ActiveProfile == pName {
						return cloned.ApplyAgentProfile("default")
					}
					return cloned.ApplyAgentProfile(pName)
				}),
			},
			&SettingItem{
				ID:          "prof_kind_" + pName,
				Name:        "  task kind",
				Options:     taskKinds,
				Value:       func() string { return cloned.Subagents.Profiles[pName].TaskKind },
				Description: "Preset tool scope: research/review (read-only), verify (read+bash), code (full edit/write/bash), custom",
				OnToggle: func() {
					p := cloned.Subagents.Profiles[pName]
					p.TaskKind = CycleOption(taskKinds, p.TaskKind)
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
					p.ExecutionMode = CycleOption(profileModes, p.ExecutionMode)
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
				Description: "Restrict this agent to read-only inspection tools",
				OnToggle: func() {
					updateProfile(cloned, pName, func(p *config.SubagentProfile) { p.ReadOnly = !p.ReadOnly })
				},
			},
			profileIntItem(cloned, pName, "prof_tokens_", "  max tokens", "Hard total token budget for this profile (0 = use global default_max_tokens)", 0, func(p *config.SubagentProfile) *int { return &p.MaxTokens }),
			profileIntItem(cloned, pName, "prof_steps_", "  max steps", "Maximum reasoning steps for this profile (0 = use global default_max_steps)", 200, func(p *config.SubagentProfile) *int { return &p.MaxSteps }),
			profileCSVItem(cloned, pName, "prof_skills_", "  skills", skillsDesc, "(none)", func(p *config.SubagentProfile) *[]string { return &p.Skills }),
			profileCSVItem(cloned, pName, "prof_tools_", "  tools", "Optional explicit comma-separated tool allowlist (leave empty to use task_kind defaults)", "(by task kind)", func(p *config.SubagentProfile) *[]string { return &p.Tools }),
			profileOptItem(cloned, pName, "prof_provider_", "  provider", "Connect this agent to a saved /provider (inherits its endpoint, API protocol, headers, and key)", "(inherit)", providerOpts, func(p *config.SubagentProfile) *string { return &p.Provider }),
			profileTextItem(cloned, pName, "prof_endpoint_", "  endpoint", "Direct OpenAI-compatible or vLLM endpoint URL for this subagent (e.g. http://host:8000/v1; empty inherits)", "(inherit)",
				func(p config.SubagentProfile) string { return p.Endpoint },
				func(p *config.SubagentProfile, v string) error {
					if err := config.ValidateSubagentEndpoint(v); err != nil {
						return err
					}
					p.Endpoint = v
					return nil
				}, transporthttp.RedactURL),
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
					updateProfile(cloned, pName, func(p *config.SubagentProfile) { p.APIKey = strings.TrimSpace(newVal) })
					return nil
				},
			},
			profileTextItem(cloned, pName, "prof_model_", "  model", "Optional model ID override for this agent (leave empty to inherit parent model)", "(inherit)",
				func(p config.SubagentProfile) string { return p.Model },
				func(p *config.SubagentProfile, v string) error { p.Model = v; return nil }, nil),
			profileOptItem(cloned, pName, "prof_reason_", "  reasoning effort", "Optional reasoning effort override for this agent", "(inherit)", reasoningOpts, func(p *config.SubagentProfile) *string { return &p.ReasoningEffort }),
			profileTextItem(cloned, pName, "prof_prompt_", "  system prompt", "Focused role instructions injected into this agent's system prompt", "(default)",
				func(p config.SubagentProfile) string { return p.SystemPrompt },
				func(p *config.SubagentProfile, v string) error { p.SystemPrompt = v; return nil },
				func(v string) string { return style.TruncateRunes(strings.TrimSpace(v), 40) }),
			&SettingItem{
				ID:          "prof_del_" + pName,
				Name:        "  delete profile",
				Value:       func() string { return "[delete]" },
				Description: fmt.Sprintf("Delete agent profile '%s'", pName),
				OnAction: MenuAction(func() error {
					ans, err := ReadMenuField(sr, sigChan, rlOutput, theme, "Delete agent profile", "Type yes to remove "+pName, "Confirm", "", nil)
					if err != nil {
						return err
					}
					if strings.EqualFold(strings.TrimSpace(ans), "yes") || strings.EqualFold(strings.TrimSpace(ans), "y") {
						delete(cloned.Subagents.Profiles, pName)
						if cloned.Subagents.ActiveProfile == pName {
							cloned.Subagents.ActiveProfile = ""
						}
					}
					return nil
				}),
			},
		)
	}
	return items
}

// RunInteractiveSubagentsConfig opens the interactive TUI configurator for
// subagent orchestration mode, budgets, and named agent profiles.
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

	isTTY, runErr := WithAltScreenTerminal(rlInput, rlOutput, func() error {
		sr := NewSessionReader(rlInput)
		defer sr.Close()

		sigChan := make(chan os.Signal, 1)
		terminal.NotifyResize(sigChan)
		defer signal.Stop(sigChan)

		itemsProvider := func() []*SettingItem {
			items := BuildSubagentGlobalItems(cloned)
			return append(items, BuildSubagentProfileItems(cloned, availableSkills, sr, sigChan, rlOutput, theme)...)
		}

		extraRender := func(buf *strings.Builder) {
			if len(cloned.Subagents.Profiles) == 0 {
				return
			}
			buf.WriteString("\n  " + style.NewStyle().Foreground(theme.Primary).Bold(true).Render("agent profiles overview:") + "\n")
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
				activeMark := " "
				if cloned.Subagents.ActiveProfile == name {
					activeMark = style.NewStyle().Foreground(theme.Primary).Bold(true).Render("➔")
				}
				buf.WriteString(fmt.Sprintf("  %s ◈ %s  %-8s %-10s %-9s  model: %-16s  endpoint: %s\n",
					activeMark, nameStyled, p.TaskKind, p.ExecutionMode, tokStr, style.TruncateRunes(modelStr, 16), route))
			}
		}

		return RunSettingsMenuLoop(sr, rlOutput, theme, "agents & subagents orchestration", itemsProvider, extraRender)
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
		lowerTrimmed := strings.ToLower(trimmed)
		if strings.HasPrefix(lowerTrimmed, "http://") || strings.HasPrefix(lowerTrimmed, "https://") {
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
	lowerTarget := strings.ToLower(targetTrimmed)
	if strings.HasPrefix(lowerTarget, "http://") || strings.HasPrefix(lowerTarget, "https://") {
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
