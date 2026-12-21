package config

import (
	"fmt"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/gni/loop/pkg/domain/limits"
	"slices"
)

// LimitSettingSpec describes one editable field under Config.Limits.
type LimitSettingSpec struct {
	Key         string
	Field       string
	Name        string
	Description string
	Kind        string // "int", "duration", "budget"
}

type limitSpecEntry struct {
	spec LimitSettingSpec
	limits.Spec
	budgetKey string
}

var limitSpecEntries = func() []limitSpecEntry {
	specs := limits.Specs()
	entries := make([]limitSpecEntry, 0, len(specs)+6)
	for _, s := range specs {
		var desc string
		if s.Kind == "duration" {
			desc = fmt.Sprintf("%s (default %s, %s to %s; 0 resets to default)", s.Description, s.DefaultDur, s.MinDur, s.MaxDur)
		} else {
			bounds := fmt.Sprintf("default %d, min %d; 0 resets to default", s.DefaultInt, s.MinInt)
			if s.MaxInt > 0 {
				bounds = fmt.Sprintf("default %d, %d-%d; 0 resets to default", s.DefaultInt, s.MinInt, s.MaxInt)
			}
			desc = fmt.Sprintf("%s (%s)", s.Description, bounds)
		}
		entries = append(entries, limitSpecEntry{
			spec: LimitSettingSpec{
				Key:         "limits." + s.Field,
				Field:       s.Field,
				Name:        s.Name,
				Description: desc,
				Kind:        s.Kind,
			},
			Spec: s,
		})
	}
	for _, effort := range []string{"minimal", "low", "medium", "high", "xhigh", "max"} {
		entries = append(entries, budgetLimitEntry(effort))
	}
	return entries
}()

func budgetLimitEntry(effort string) limitSpecEntry {
	def := limits.DefaultReasoningBudgets()[effort]
	defLabel := strconv.Itoa(def)
	if def < 0 {
		defLabel = "-1 (unbounded)"
	}
	field := "reasoning_token_budgets." + effort
	return limitSpecEntry{
		spec: LimitSettingSpec{
			Key:         "limits." + field,
			Field:       field,
			Name:        "reasoning budget (" + effort + ")",
			Description: fmt.Sprintf("Thinking token budget for %s effort (default %s, 1-%d or -1 unbounded; 0 resets to default)", effort, defLabel, limits.AbsoluteMaxReasoningBudget),
			Kind:        "budget",
		},
		Spec: limits.Spec{
			MinInt:     1,
			MaxInt:     limits.AbsoluteMaxReasoningBudget,
			DefaultInt: def,
		},
		budgetKey: effort,
	}
}

var limitSpecByKey = func() map[string]limitSpecEntry {
	m := make(map[string]limitSpecEntry, len(limitSpecEntries)*2)
	for _, entry := range limitSpecEntries {
		m[entry.spec.Key] = entry
		m[entry.spec.Field] = entry
	}
	return m
}()

// LimitSettingSpecs returns all editable limit settings in display order.
func LimitSettingSpecs() []LimitSettingSpec {
	out := make([]LimitSettingSpec, len(limitSpecEntries))
	for i, entry := range limitSpecEntries {
		out[i] = entry.spec
	}
	return out
}

// LimitSettingKeys returns all dotted limits.* keys sorted alphabetically.
func LimitSettingKeys() []string {
	keys := make([]string, len(limitSpecEntries))
	for i, entry := range limitSpecEntries {
		keys[i] = entry.spec.Key
	}
	slices.Sort(keys)
	return keys
}

// EditableSettingKeys returns top-level setting keys plus dotted limits.*, crypt.*, and subagents.* keys.
func EditableSettingKeys() []string {
	top := SettingKeys()
	lim := LimitSettingKeys()
	cr := CryptSettingKeys()
	sub := SubagentSettingKeys()
	out := make([]string, 0, len(top)+len(lim)+len(cr)+len(sub))
	out = append(out, top...)
	out = append(out, lim...)
	out = append(out, cr...)
	out = append(out, sub...)
	slices.Sort(out)
	return out
}

// IsLimitSettingKey reports whether key addresses a limits.* setting.
func IsLimitSettingKey(key string) bool {
	key = strings.ToLower(strings.TrimSpace(key))
	if !strings.HasPrefix(key, "limits.") {
		return false
	}
	_, ok := limitSpecByKey[key]
	return ok
}

// FormatLimitsSummary reports how many operational limits differ from defaults.
func FormatLimitsSummary(l limits.Limits) string {
	resolved := limits.Resolve(l)
	defaults := limits.Defaults()
	customized := 0
	for _, entry := range limitSpecEntries {
		switch entry.spec.Kind {
		case "int":
			if entry.GetInt(&resolved) != entry.GetInt(&defaults) {
				customized++
			}
		case "duration":
			if entry.GetDur(&resolved) != entry.GetDur(&defaults) {
				customized++
			}
		case "budget":
			if resolved.ReasoningTokenBudgets[entry.budgetKey] != defaults.ReasoningTokenBudgets[entry.budgetKey] {
				customized++
			}
		}
	}
	if customized == 0 {
		return "default"
	}
	return fmt.Sprintf("%d customized", customized)
}

// LimitSettingValue returns the effective human-readable value for a limits.* key.
func (cfg *Config) LimitSettingValue(key string) (string, error) {
	if cfg == nil {
		return "", fmt.Errorf("config is nil")
	}
	normalized := strings.ToLower(strings.TrimSpace(key))
	entry, ok := limitSpecByKey[normalized]
	if !ok {
		return "", fmt.Errorf("unknown limit key: %s", key)
	}
	resolved := limits.Resolve(cfg.Limits)
	switch entry.spec.Kind {
	case "int":
		return strconv.Itoa(entry.GetInt(&resolved)), nil
	case "duration":
		return entry.GetDur(&resolved).String(), nil
	case "budget":
		if val, exists := resolved.ReasoningTokenBudgets[entry.budgetKey]; exists {
			return strconv.Itoa(val), nil
		}
		return strconv.Itoa(entry.DefaultInt), nil
	default:
		return "", fmt.Errorf("unsupported limit kind for %s", key)
	}
}

// SetLimitValue validates and updates one limits.* setting on cfg.
func (cfg *Config) SetLimitValue(key, raw string) error {
	if cfg == nil {
		return fmt.Errorf("config is nil")
	}
	normalized := strings.ToLower(strings.TrimSpace(key))
	entry, ok := limitSpecByKey[normalized]
	if !ok {
		return fmt.Errorf("unknown limit key: %s", key)
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fmt.Errorf("%s requires a value", entry.spec.Key)
	}
	resetToDefault := strings.EqualFold(trimmed, "default") || trimmed == "0"

	candidate := limits.Resolve(cfg.Limits)
	if candidate.ReasoningTokenBudgets == nil {
		candidate.ReasoningTokenBudgets = limits.DefaultReasoningBudgets()
	} else {
		candidate.ReasoningTokenBudgets = maps.Clone(candidate.ReasoningTokenBudgets)
	}

	switch entry.spec.Kind {
	case "int":
		val := entry.DefaultInt
		if !resetToDefault {
			n, err := strconv.Atoi(trimmed)
			if err != nil {
				return fmt.Errorf("%s must be an integer", entry.spec.Key)
			}
			if n < entry.MinInt || (entry.MaxInt > 0 && n > entry.MaxInt) {
				if entry.MaxInt > 0 {
					return fmt.Errorf("%s must be between %d and %d (or 0 for default)", entry.spec.Key, entry.MinInt, entry.MaxInt)
				}
				return fmt.Errorf("%s must be at least %d (or 0 for default)", entry.spec.Key, entry.MinInt)
			}
			val = n
		}
		if entry.spec.Field == "grep_default_limit" && val > candidate.GrepMaxLimit {
			return fmt.Errorf("%s (%d) cannot exceed limits.grep_max_limit (%d)", entry.spec.Key, val, candidate.GrepMaxLimit)
		}
		entry.SetInt(&candidate, val)

	case "duration":
		val := entry.DefaultDur
		if !resetToDefault {
			d, err := time.ParseDuration(trimmed)
			if err != nil {
				return fmt.Errorf("%s must be a duration such as %s (%s to %s, or 0 for default)", entry.spec.Key, entry.DefaultDur, entry.MinDur, entry.MaxDur)
			}
			if d < entry.MinDur || d > entry.MaxDur {
				return fmt.Errorf("%s must be between %s and %s (or 0 for default)", entry.spec.Key, entry.MinDur, entry.MaxDur)
			}
			val = d
		}
		entry.SetDur(&candidate, val)

	case "budget":
		val := entry.DefaultInt
		if !resetToDefault {
			if strings.EqualFold(trimmed, "unbounded") {
				val = -1
			} else {
				n, err := strconv.Atoi(trimmed)
				if err != nil {
					return fmt.Errorf("%s must be an integer, -1 (unbounded), or 0 (default)", entry.spec.Key)
				}
				if n != -1 && (n < entry.MinInt || n > entry.MaxInt) {
					return fmt.Errorf("%s must be between %d and %d, -1 (unbounded), or 0 (default)", entry.spec.Key, entry.MinInt, entry.MaxInt)
				}
				val = n
			}
		}
		candidate.ReasoningTokenBudgets[entry.budgetKey] = val
	}

	cfg.Limits = limits.Resolve(candidate)
	return nil
}
