package config

import (
	"fmt"
	"maps"
	"sort"
	"strconv"
	"strings"
	"time"

	"loop/pkg/domain/limits"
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
	spec       LimitSettingSpec
	minInt     int
	maxInt     int // 0 means any positive integer
	defaultInt int
	minDur     time.Duration
	maxDur     time.Duration
	defaultDur time.Duration
	budgetKey  string
	getInt     func(*limits.Limits) int
	setInt     func(*limits.Limits, int)
	getDur     func(*limits.Limits) time.Duration
	setDur     func(*limits.Limits, time.Duration)
}

var limitSpecEntries = []limitSpecEntry{
	// Concurrency and tasks
	intLimitEntry("parallel_tool_workers", "parallel tool workers", "Max concurrent tool workers", limits.DefaultParallelWorkers, 1, limits.AbsoluteMaxParallelWorkers,
		func(l *limits.Limits) int { return l.ParallelToolWorkers }, func(l *limits.Limits, v int) { l.ParallelToolWorkers = v }),
	intLimitEntry("max_tracked_tasks", "max tracked tasks", "Max background tasks retained in the registry", limits.DefaultMaxTrackedTasks, 1, limits.AbsoluteMaxTrackedTasks,
		func(l *limits.Limits) int { return l.MaxTrackedTasks }, func(l *limits.Limits, v int) { l.MaxTrackedTasks = v }),
	intLimitEntry("max_supervised_tasks", "max supervised tasks", "Max supervised tasks retained", limits.DefaultSupervisedTasks, 1, limits.AbsoluteMaxTrackedTasks,
		func(l *limits.Limits) int { return l.MaxSupervisedTasks }, func(l *limits.Limits, v int) { l.MaxSupervisedTasks = v }),
	durLimitEntry("task_retention_grace", "task retention grace", "Retention grace period for finished tasks", limits.DefaultTaskRetentionGrace, limits.DefaultTaskRetentionGrace, limits.AbsoluteMaxTaskRetention,
		func(l *limits.Limits) time.Duration { return l.TaskRetentionGrace }, func(l *limits.Limits, v time.Duration) { l.TaskRetentionGrace = v }),
	intLimitEntry("max_subagent_depth", "max subagent depth (limit)", "Upper bound on nested subagent delegation depth", limits.DefaultMaxSubagentDepth, 1, limits.AbsoluteMaxSubagentDepth,
		func(l *limits.Limits) int { return l.MaxSubagentDepth }, func(l *limits.Limits, v int) { l.MaxSubagentDepth = v }),
	intLimitEntry("repeat_guard_limit", "repeat guard limit (limit)", "Repetition guard consecutive streak ceiling", limits.DefaultConsecutiveLimit, limits.AbsoluteMinConsecutiveLimit, limits.AbsoluteMaxConsecutiveLimit,
		func(l *limits.Limits) int { return l.ConsecutiveLimit }, func(l *limits.Limits, v int) { l.ConsecutiveLimit = v }),

	// Tool output and file reading
	intLimitEntry("max_output_lines", "max output lines", "Max tool output lines before truncation", limits.DefaultToolOutputLines, 1, limits.AbsoluteMaxToolOutputLines,
		func(l *limits.Limits) int { return l.MaxOutputLines }, func(l *limits.Limits, v int) { l.MaxOutputLines = v }),
	intLimitEntry("max_output_bytes", "max output bytes", "Max tool output bytes before truncation", limits.DefaultToolOutputBytes, 1, limits.AbsoluteMaxToolOutputBytes,
		func(l *limits.Limits) int { return l.MaxOutputBytes }, func(l *limits.Limits, v int) { l.MaxOutputBytes = v }),
	intLimitEntry("max_read_file_bytes", "max read file bytes", "Max bytes read from a single file", limits.DefaultReadFileBytes, 1, limits.AbsoluteMaxReadFileBytes,
		func(l *limits.Limits) int { return l.MaxReadFileBytes }, func(l *limits.Limits, v int) { l.MaxReadFileBytes = v }),
	intLimitEntry("read_max_line_length", "read max line length", "Max characters per line returned by read", limits.DefaultReadLineLength, 1, limits.AbsoluteMaxLineLength,
		func(l *limits.Limits) int { return l.ReadMaxLineLength }, func(l *limits.Limits, v int) { l.ReadMaxLineLength = v }),
	intLimitEntry("max_windows_per_target", "max windows per target", "Max tracked read windows per file", limits.DefaultWindowsPerTarget, 1, limits.AbsoluteMaxWindowsPerTarget,
		func(l *limits.Limits) int { return l.WindowsPerTarget }, func(l *limits.Limits, v int) { l.WindowsPerTarget = v }),

	// Search and directory listing
	intLimitEntry("grep_default_limit", "grep default limit", "Default max grep matches per call", limits.DefaultGrepDefaultLimit, 1, limits.AbsoluteMaxGrepLimit,
		func(l *limits.Limits) int { return l.GrepDefaultLimit }, func(l *limits.Limits, v int) { l.GrepDefaultLimit = v }),
	intLimitEntry("grep_max_limit", "grep max limit", "Hard ceiling on grep matches per call", limits.DefaultGrepMaxLimit, 1, limits.AbsoluteMaxGrepLimit,
		func(l *limits.Limits) int { return l.GrepMaxLimit }, func(l *limits.Limits, v int) { l.GrepMaxLimit = v }),
	intLimitEntry("grep_max_line_length", "grep max line length", "Max characters per grep match line", limits.DefaultGrepLineLength, 1, limits.AbsoluteMaxLineLength,
		func(l *limits.Limits) int { return l.GrepMaxLineLength }, func(l *limits.Limits, v int) { l.GrepMaxLineLength = v }),
	intLimitEntry("grep_max_output_bytes", "grep max output bytes", "Max total grep output bytes", limits.DefaultGrepOutputBytes, 1, limits.AbsoluteMaxGrepOutputBytes,
		func(l *limits.Limits) int { return l.GrepMaxOutputBytes }, func(l *limits.Limits, v int) { l.GrepMaxOutputBytes = v }),
	intLimitEntry("grep_max_file_bytes", "grep max file bytes", "Max single file size scanned by grep", limits.DefaultGrepFileBytes, 1, limits.AbsoluteMaxGrepFileBytes,
		func(l *limits.Limits) int { return l.GrepMaxFileBytes }, func(l *limits.Limits, v int) { l.GrepMaxFileBytes = v }),
	intLimitEntry("find_max_results", "find max results", "Max matches returned by find_files", limits.DefaultFindLimit, 1, limits.AbsoluteMaxFindResults,
		func(l *limits.Limits) int { return l.FindMaxResults }, func(l *limits.Limits, v int) { l.FindMaxResults = v }),
	intLimitEntry("list_max_entries", "list max entries", "Max entries returned by list_directory", limits.DefaultListEntries, 1, limits.AbsoluteMaxListEntries,
		func(l *limits.Limits) int { return l.ListMaxEntries }, func(l *limits.Limits, v int) { l.ListMaxEntries = v }),
	intLimitEntry("list_max_depth", "list max depth", "Max traversal depth for list_directory", limits.DefaultListDepth, 1, limits.AbsoluteMaxListDepth,
		func(l *limits.Limits) int { return l.ListMaxDepth }, func(l *limits.Limits, v int) { l.ListMaxDepth = v }),

	// Compaction and completion budgets
	intLimitEntry("compaction_reserve_tokens", "compaction reserve tokens", "Tokens reserved for compaction summary generation", limits.DefaultCompactionReserve, 1, limits.AbsoluteMaxCompactionTokens,
		func(l *limits.Limits) int { return l.CompactionReserveTokens }, func(l *limits.Limits, v int) { l.CompactionReserveTokens = v }),
	intLimitEntry("compaction_keep_recent_tokens", "compaction keep recent tokens", "Recent token budget retained verbatim after compaction", limits.DefaultCompactionKeepRecent, 1, limits.AbsoluteMaxCompactionTokens,
		func(l *limits.Limits) int { return l.CompactionKeepRecentTokens }, func(l *limits.Limits, v int) { l.CompactionKeepRecentTokens = v }),
	intLimitEntry("max_completion_tokens_floor", "completion token floor", "Minimum completion token allocation floor", limits.DefaultCompletionTokenFloor, 1, limits.AbsoluteMaxCompletionFloor,
		func(l *limits.Limits) int { return l.CompletionTokenFloor }, func(l *limits.Limits, v int) { l.CompletionTokenFloor = v }),

	// Skills, audit, and naming
	intLimitEntry("skill_desc_max_bytes", "skill desc max bytes", "Max skill description length in bytes", limits.DefaultSkillDescBytes, 1, limits.AbsoluteMaxSkillDescBytes,
		func(l *limits.Limits) int { return l.SkillDescMaxBytes }, func(l *limits.Limits, v int) { l.SkillDescMaxBytes = v }),
	intLimitEntry("skill_content_max_bytes", "skill content max bytes", "Max skill instruction body size in bytes", limits.DefaultSkillContentBytes, 1, limits.AbsoluteMaxSkillContentBytes,
		func(l *limits.Limits) int { return l.SkillContentMaxBytes }, func(l *limits.Limits, v int) { l.SkillContentMaxBytes = v }),
	intLimitEntry("agent_name_max_chars", "agent name max chars", "Max length of a subagent name", limits.DefaultNameMaxLength, 1, limits.AbsoluteMaxNameLength,
		func(l *limits.Limits) int { return l.NameMaxLength }, func(l *limits.Limits, v int) { l.NameMaxLength = v }),
	intLimitEntry("audit_truncation_chars", "audit truncation chars", "Max characters kept per audit log entry", limits.DefaultAuditTruncationChars, 1, 0,
		func(l *limits.Limits) int { return l.AuditTruncationChars }, func(l *limits.Limits, v int) { l.AuditTruncationChars = v }),

	// MCP and terminal timing
	intLimitEntry("mcp_server_workers", "MCP server workers", "Concurrent MCP startup workers", limits.DefaultMCPServerWorkers, 1, limits.AbsoluteMaxMCPServerWorkers,
		func(l *limits.Limits) int { return l.MCPServerWorkers }, func(l *limits.Limits, v int) { l.MCPServerWorkers = v }),
	durLimitEntry("mcp_connect_timeout", "MCP connect timeout", "Timeout for initial MCP SSE endpoint and headers", limits.DefaultMCPConnectTimeout, 100*time.Millisecond, limits.AbsoluteMaxMCPConnectTimeout,
		func(l *limits.Limits) time.Duration { return l.MCPConnectTimeout }, func(l *limits.Limits, v time.Duration) { l.MCPConnectTimeout = v }),
	durLimitEntry("mcp_request_timeout", "MCP request timeout", "Timeout for a single MCP JSON-RPC request", limits.DefaultMCPRequestTimeout, time.Second, limits.AbsoluteMaxMCPRequestTimeout,
		func(l *limits.Limits) time.Duration { return l.MCPRequestTimeout }, func(l *limits.Limits, v time.Duration) { l.MCPRequestTimeout = v }),
	durLimitEntry("escape_disambiguation", "escape disambiguation", "Wait window distinguishing lone Esc from ANSI sequences", limits.DefaultEscapeDisambiguation, time.Millisecond, limits.AbsoluteMaxEscapeDisambiguation,
		func(l *limits.Limits) time.Duration { return l.EscapeDisambiguation }, func(l *limits.Limits, v time.Duration) { l.EscapeDisambiguation = v }),

	// Per-effort reasoning token budgets
	budgetLimitEntry("minimal"),
	budgetLimitEntry("low"),
	budgetLimitEntry("medium"),
	budgetLimitEntry("high"),
	budgetLimitEntry("xhigh"),
	budgetLimitEntry("max"),
}

func intLimitEntry(field, name, desc string, def, minVal, maxVal int, getter func(*limits.Limits) int, setter func(*limits.Limits, int)) limitSpecEntry {
	bounds := fmt.Sprintf("default %d, min %d; 0 resets to default", def, minVal)
	if maxVal > 0 {
		bounds = fmt.Sprintf("default %d, %d-%d; 0 resets to default", def, minVal, maxVal)
	}
	return limitSpecEntry{
		spec: LimitSettingSpec{
			Key:         "limits." + field,
			Field:       field,
			Name:        name,
			Description: fmt.Sprintf("%s (%s)", desc, bounds),
			Kind:        "int",
		},
		minInt:     minVal,
		maxInt:     maxVal,
		defaultInt: def,
		getInt:     getter,
		setInt:     setter,
	}
}

func durLimitEntry(field, name, desc string, def, minVal, maxVal time.Duration, getter func(*limits.Limits) time.Duration, setter func(*limits.Limits, time.Duration)) limitSpecEntry {
	return limitSpecEntry{
		spec: LimitSettingSpec{
			Key:         "limits." + field,
			Field:       field,
			Name:        name,
			Description: fmt.Sprintf("%s (default %s, %s to %s; 0 resets to default)", desc, def, minVal, maxVal),
			Kind:        "duration",
		},
		minDur:     minVal,
		maxDur:     maxVal,
		defaultDur: def,
		getDur:     getter,
		setDur:     setter,
	}
}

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
		minInt:     1,
		maxInt:     limits.AbsoluteMaxReasoningBudget,
		defaultInt: def,
		budgetKey:  effort,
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
	sort.Strings(keys)
	return keys
}

// EditableSettingKeys returns top-level setting keys plus dotted limits.* and crypt.* keys.
func EditableSettingKeys() []string {
	top := SettingKeys()
	lim := LimitSettingKeys()
	cr := CryptSettingKeys()
	out := make([]string, 0, len(top)+len(lim)+len(cr))
	out = append(out, top...)
	out = append(out, lim...)
	out = append(out, cr...)
	sort.Strings(out)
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
			if entry.getInt(&resolved) != entry.getInt(&defaults) {
				customized++
			}
		case "duration":
			if entry.getDur(&resolved) != entry.getDur(&defaults) {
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
		return strconv.Itoa(entry.getInt(&resolved)), nil
	case "duration":
		return entry.getDur(&resolved).String(), nil
	case "budget":
		if val, exists := resolved.ReasoningTokenBudgets[entry.budgetKey]; exists {
			return strconv.Itoa(val), nil
		}
		return strconv.Itoa(entry.defaultInt), nil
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
		val := entry.defaultInt
		if !resetToDefault {
			n, err := strconv.Atoi(trimmed)
			if err != nil {
				return fmt.Errorf("%s must be an integer", entry.spec.Key)
			}
			if n < entry.minInt || (entry.maxInt > 0 && n > entry.maxInt) {
				if entry.maxInt > 0 {
					return fmt.Errorf("%s must be between %d and %d (or 0 for default)", entry.spec.Key, entry.minInt, entry.maxInt)
				}
				return fmt.Errorf("%s must be at least %d (or 0 for default)", entry.spec.Key, entry.minInt)
			}
			val = n
		}
		if entry.spec.Field == "grep_default_limit" && val > candidate.GrepMaxLimit {
			return fmt.Errorf("%s (%d) cannot exceed limits.grep_max_limit (%d)", entry.spec.Key, val, candidate.GrepMaxLimit)
		}
		entry.setInt(&candidate, val)

	case "duration":
		val := entry.defaultDur
		if !resetToDefault {
			d, err := time.ParseDuration(trimmed)
			if err != nil {
				return fmt.Errorf("%s must be a duration such as %s (%s to %s, or 0 for default)", entry.spec.Key, entry.defaultDur, entry.minDur, entry.maxDur)
			}
			if d < entry.minDur || d > entry.maxDur {
				return fmt.Errorf("%s must be between %s and %s (or 0 for default)", entry.spec.Key, entry.minDur, entry.maxDur)
			}
			val = d
		}
		entry.setDur(&candidate, val)

	case "budget":
		val := entry.defaultInt
		if !resetToDefault {
			if strings.EqualFold(trimmed, "unbounded") {
				val = -1
			} else {
				n, err := strconv.Atoi(trimmed)
				if err != nil {
					return fmt.Errorf("%s must be an integer, -1 (unbounded), or 0 (default)", entry.spec.Key)
				}
				if n != -1 && (n < entry.minInt || n > entry.maxInt) {
					return fmt.Errorf("%s must be between %d and %d, -1 (unbounded), or 0 (default)", entry.spec.Key, entry.minInt, entry.maxInt)
				}
				val = n
			}
		}
		candidate.ReasoningTokenBudgets[entry.budgetKey] = val
	}

	cfg.Limits = limits.Resolve(candidate)
	return nil
}
