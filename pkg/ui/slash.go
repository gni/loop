package ui

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/domain/model"
	"github.com/gni/loop/pkg/resources"
	"github.com/gni/loop/pkg/ui/slash"
)

// ExtraSlashItems lists templates and executable extensions in dispatch order.
func ExtraSlashItems(a *agent.Agent) []slash.Item {
	templates := resources.PromptTemplates(a.PromptDirectories())
	var items []slash.Item
	for name, tpl := range templates {
		if name == "" || strings.ContainsAny(name, " \t\r\n") || slash.Builtin("/"+strings.ToLower(name)) != "" {
			continue
		}
		desc := strings.TrimSpace(tpl.Description)
		if desc == "" {
			desc = "prompt template"
		}
		items = append(items, slash.Item{Name: "/" + name, Description: desc})
	}
	for _, ext := range listAgentExtensions(a, templates) {
		items = append(items, slash.Item{Name: ext.Name, Description: ext.Location + " extension"})
	}
	slices.SortFunc(items, func(a, b slash.Item) int { return strings.Compare(a.Name, b.Name) })
	return items
}

// SlashCommands supplies the same live choices to the inline menu and Tab.
func SlashCommands(a *agent.Agent, query string, extras []slash.Item) ([]slash.Item, string) {
	return slash.Filter(query, extras, func(cmd, rest string) []slash.Item {
		return slashOptions(a, cmd, rest)
	})
}

var settingKeys = config.EditableSettingKeys()

func slashOptions(a *agent.Agent, cmd, rest string) []slash.Item {
	sub, _, nested := strings.Cut(rest, " ")
	prefix := cmd + " "
	if nested {
		prefix += sub + " "
	}
	var items []slash.Item
	add := func(name, desc string) {
		items = append(items, slash.Item{Name: prefix + name, Description: desc})
	}
	switch cmd {
	case "/config", "/set":
		if nested && (cmd != "/config" || sub != "set") {
			return nil
		}
		for _, k := range settingKeys {
			items = append(items, slash.Item{Name: prefix + k, Args: "<value>", Description: "set " + k, TakesArgs: true})
		}
	case "/skills":
		if nested && sub == "load" {
			for _, skill := range a.GetActiveSkills() {
				desc := strings.TrimSpace(skill.Description)
				if desc == "" {
					desc = "load skill"
				}
				add(skill.Name, desc)
			}
		}
	case "/model":
		if a == nil || (nested && sub != "set" && sub != "list" && sub != "ls") {
			return nil
		}
		models := a.SessionModels()
		a.LLMProviderMu.RLock()
		if cfg := a.Config; cfg != nil {
			models = append(models, cfg.Providers[cfg.ActiveProvider].Models...)
		}
		a.LLMProviderMu.RUnlock()
		active := a.LiveSettings().Model
		for _, m := range models {
			if m.ID == "" {
				continue
			}
			tags := ModelMetaTags(m)
			if strings.EqualFold(m.ID, active) {
				tags = append([]string{"active"}, tags...)
			}
			if len(tags) == 0 {
				tags = append(tags, "model")
			}
			add(m.ID, strings.Join(tags, " · "))
		}
	case "/provider":
		if nested && sub != "select" && sub != "use" && sub != "remove" && sub != "delete" {
			return nil
		}
		add("default", "provider profile")
		if a != nil {
			a.LLMProviderMu.RLock()
			if a.Config != nil {
				for _, name := range slices.Sorted(maps.Keys(a.Config.Providers)) {
					add(name, "provider profile")
				}
			}
			a.LLMProviderMu.RUnlock()
		}
	case "/mcp":
		if a != nil && nested && (sub == "enable" || sub == "disable" || sub == "remove" || sub == "delete") {
			a.LLMProviderMu.RLock()
			if a.Config != nil {
				for _, name := range slices.Sorted(maps.Keys(a.Config.MCPServers)) {
					add(name, "MCP server")
				}
			}
			a.LLMProviderMu.RUnlock()
		}
	case "/price":
		if a == nil {
			return nil
		}
		if nested && sub == "currency" {
			for _, sym := range config.CurrencyPresets() {
				add(sym, "currency symbol")
			}
			add("CHF", "custom currency code example")
		} else if nested && (sub == "remove" || sub == "delete" || sub == "rm" || sub == "clear") {
			a.LLMProviderMu.RLock()
			if a.Config != nil {
				for _, id := range slices.Sorted(maps.Keys(a.Config.ModelPricing)) {
					add(id, config.FormatPricingSummaryIn(a.Config.Currency, a.Config.ModelPricing[id]))
				}
			}
			a.LLMProviderMu.RUnlock()
		}
	case "/agent":
		if a == nil {
			return nil
		}
		if nested && (sub == "remove" || sub == "delete" || sub == "rm" || sub == "endpoint" || sub == "connect" || sub == "provider") {
			cfg := a.SubagentsConfig()
			for _, name := range slices.Sorted(maps.Keys(cfg.Profiles)) {
				add(name, cfg.Profiles[name].TaskKind+" profile")
			}
		} else if nested && (sub == "inspect" || sub == "show") {
			for _, r := range a.SubagentRuns() {
				add(r.ID, fmt.Sprintf("%s (%s · %s)", r.Name, r.TaskKind, r.Status))
			}
		}
	case "/tools":
		if nested && (sub == "enable" || sub == "disable" || sub == "toggle") {
			if sub == "enable" {
				add("all", "enable all tools")
			}
			if a != nil && a.Registry != nil {
				for _, name := range slices.Sorted(maps.Keys(a.Registry.GetAllExecutors())) {
					add(name, sub+" tool")
				}
			}
		}
	case "/task", "/kill", "/status", "/ps":
		if nested && (cmd != "/task" || !slices.Contains([]string{"view", "status", "info", "stream", "kill", "stop", "remove", "delete"}, sub)) {
			return nil
		}
		if a != nil {
			for _, task := range a.ListTasks() {
				desc := strings.TrimSpace(task.Command)
				if desc == "" {
					desc = task.Status
				}
				add(task.ID, desc)
			}
		}
	}
	return items
}

func ModelMetaTags(m model.Model) []string {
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
