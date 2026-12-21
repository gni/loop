package config

import (
	"fmt"
	"maps"
	"reflect"
	"slices"

	"github.com/gni/loop/pkg/domain/model"
)

func cloneOAuthConfig(oauth *OAuthConfig) *OAuthConfig {
	if oauth == nil {
		return nil
	}
	copied := *oauth
	copied.Scopes = slices.Clone(oauth.Scopes)
	return &copied
}

func CopyMCPServers(servers map[string]MCPServerConfig) map[string]MCPServerConfig {
	if servers == nil {
		return nil
	}
	out := make(map[string]MCPServerConfig, len(servers))
	for name, cfg := range servers {
		copied := cfg
		copied.OAuth = cloneOAuthConfig(cfg.OAuth)
		copied.Args = slices.Clone(cfg.Args)
		copied.Env = maps.Clone(cfg.Env)
		copied.Headers = maps.Clone(cfg.Headers)
		out[name] = copied
	}
	return out
}

func CopyProviders(providers map[string]ProviderConfig) map[string]ProviderConfig {
	if providers == nil {
		return nil
	}
	out := make(map[string]ProviderConfig, len(providers))
	for name, p := range providers {
		copied := p
		copied.OAuth = cloneOAuthConfig(p.OAuth)
		copied.Headers = maps.Clone(p.Headers)
		if p.Models != nil {
			copied.Models = make([]model.Model, len(p.Models))
			for i, m := range p.Models {
				cm := m
				cm.Input = slices.Clone(m.Input)
				cm.Reasoning = slices.Clone(m.Reasoning)
				cm.Pricing = ClonePricing(m.Pricing)
				copied.Models[i] = cm
			}
		}
		out[name] = copied
	}
	return out
}

func MCPServersEqual(a, b map[string]MCPServerConfig) bool {
	if len(a) != len(b) {
		return false
	}
	for name, cfgA := range a {
		cfgB, exists := b[name]
		if !exists {
			return false
		}
		if cfgA.Type != cfgB.Type || cfgA.Command != cfgB.Command || cfgA.URL != cfgB.URL || cfgA.Enabled != cfgB.Enabled || cfgA.AlwaysLoad != cfgB.AlwaysLoad || cfgA.Exposure != cfgB.Exposure || !reflect.DeepEqual(cfgA.OAuth, cfgB.OAuth) {
			return false
		}
		if !slices.Equal(cfgA.Args, cfgB.Args) || !maps.Equal(cfgA.Env, cfgB.Env) || !maps.Equal(cfgA.Headers, cfgB.Headers) {
			return false
		}
	}
	return true
}

func Clone(cfg *Config) (*Config, error) {
	if cfg == nil {
		return nil, fmt.Errorf("configuration is unavailable")
	}
	return cloneConfig(cfg, make(map[*Config]*Config)), nil
}

func cloneConfig(cfg *Config, seen map[*Config]*Config) *Config {
	if existing, ok := seen[cfg]; ok {
		return existing
	}
	cloned := *cfg
	seen[cfg] = &cloned
	if cfg.Nostop.IntervalSeconds != nil {
		sec := *cfg.Nostop.IntervalSeconds
		cloned.Nostop.IntervalSeconds = &sec
	}
	cloned.Sources = maps.Clone(cfg.Sources)
	if cloned.Sources == nil {
		cloned.Sources = make(map[string]string)
	}
	cloned.PluginDirectories = slices.Clone(cfg.PluginDirectories)
	cloned.ExtensionDirectories = slices.Clone(cfg.ExtensionDirectories)
	cloned.PromptDirectories = slices.Clone(cfg.PromptDirectories)
	cloned.SkillDirectories = slices.Clone(cfg.SkillDirectories)
	cloned.DisabledTools = slices.Clone(cfg.DisabledTools)
	cloned.RepeatReminderThresholds = slices.Clone(cfg.RepeatReminderThresholds)
	cloned.MCPServers = CopyMCPServers(cfg.MCPServers)
	cloned.Providers = CopyProviders(cfg.Providers)
	cloned.Subagents.Profiles = CopySubagentProfiles(cfg.Subagents.Profiles)
	cloned.ModelPricing = CopyModelPricing(cfg.ModelPricing)
	cloned.Limits.ReasoningTokenBudgets = maps.Clone(cfg.Limits.ReasoningTokenBudgets)
	if cfg.ProjectBase != nil {
		cloned.ProjectBase = cloneConfig(cfg.ProjectBase, seen)
	}
	return &cloned
}
