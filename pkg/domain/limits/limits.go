// Package limits holds the operational ceilings that were previously hardcoded
// as package-level consts (search caps, guard streak bounds, task registry size,
// skill size caps, token budgets). Each value keeps a compiled default so the
// binary behaves identically when no config is supplied, but a config file can
// raise or lower it. Values are clamped on the way in: a config file is untrusted
// input, so a limit can never be pushed past its safety ceiling or below its
// minimum.
package limits

import (
	"maps"
	"sync"
	"time"
)

// Safety ceilings. These are NOT configurable: they bound whatever a config file
// is allowed to request, so a misconfigured or hostile config cannot disable a
// guard or turn a tool into an unbounded scanner.
const (
	AbsoluteMaxGrepLimit         = 1000
	AbsoluteMaxGrepOutputBytes   = 512 * 1024
	AbsoluteMaxGrepFileBytes     = 16 * 1024 * 1024
	AbsoluteMaxLineLength        = 4096
	AbsoluteMaxWindowsPerTarget  = 512
	AbsoluteMaxTrackedTasks      = 4096
	AbsoluteMaxTaskRetention     = 30 * time.Minute
	AbsoluteMaxNameLength        = 128
	AbsoluteMaxSkillDescBytes    = 8192
	AbsoluteMaxSkillContentBytes = 512 * 1024
	AbsoluteMaxCompletionFloor   = 4096

	// Truncation ceilings: a config file may lower a tool's output budget but can
	// never turn it into an unbounded scanner or an unbounded read.
	AbsoluteMaxToolOutputLines  = 4000
	AbsoluteMaxToolOutputBytes  = 512 * 1024
	AbsoluteMaxReadFileBytes    = 1024 * 1024
	AbsoluteMaxFindResults      = 2000
	AbsoluteMaxListEntries      = 1000
	AbsoluteMaxListDepth        = 8
	AbsoluteMaxParallelWorkers  = 16
	AbsoluteMaxCompactionTokens = 65536
	AbsoluteMaxMCPServerWorkers = 16
	// A connect timeout above this would make first paint slower than the value it is
	// meant to protect against; the point of the ceiling is that startup never waits
	// more than a bounded time per server.
	AbsoluteMaxMCPConnectTimeout    = 30 * time.Second
	AbsoluteMaxMCPRequestTimeout    = 60 * time.Second
	AbsoluteMaxEscapeDisambiguation = 100 * time.Millisecond
	// AbsoluteMinConsecutiveLimit keeps the repetition guard switchable-on but
	// never disabled: a guard threshold of 1 or 0 would block every call or
	// silently turn the guard off.
	AbsoluteMinConsecutiveLimit = 2
	AbsoluteMaxConsecutiveLimit = 100
	AbsoluteMaxReasoningBudget  = 32768
)

// Defaults are the historical hardcoded values.
const (
	DefaultGrepDefaultLimit     = 100
	DefaultGrepMaxLimit         = 500
	DefaultGrepLineLength       = 500
	DefaultGrepOutputBytes      = 64 * 1024
	DefaultGrepFileBytes        = 2 * 1024 * 1024
	DefaultConsecutiveLimit     = 10
	DefaultWindowsPerTarget     = 64
	DefaultMaxTrackedTasks      = 256
	DefaultTaskRetentionGrace   = time.Minute
	DefaultAuditTruncationChars = 1500
	DefaultNameMaxLength        = 64
	DefaultSkillDescBytes       = 2048
	DefaultSkillContentBytes    = 128 * 1024
	DefaultCompletionTokenFloor = 512
	DefaultSupervisedTasks      = 512
	DefaultMaxCompletionTokens  = 16384

	// Truncation defaults: two independent limits, first hit wins. The per-line
	// cap is the grep match cap; the read line cap is the
	// historical read per-line cap.
	DefaultToolOutputLines     = 2000
	DefaultToolOutputBytes     = 50 * 1024
	DefaultRetainedOutputBytes = 8192
	DefaultReadFileBytes       = 500 * 1024
	DefaultReadLineLength      = 1000
	DefaultFindLimit           = 500
	DefaultListEntries         = 150
	DefaultListDepth           = 3
	DefaultParallelWorkers     = 8
	DefaultCompactionReserve   = 16384

	// MCP startup defaults. ConnectTimeout bounds the wait for the SSE endpoint event
	// and for the response headers; RequestTimeout bounds a single JSON-RPC call.
	// ConnectTimeout is deliberately far below the historical 5s endpoint wait so a
	// server that never emits an endpoint event fails fast instead of stalling first
	// paint.
	DefaultMCPServerWorkers  = 4
	DefaultMCPConnectTimeout = 2 * time.Second
	DefaultMCPRequestTimeout = 15 * time.Second

	// EscapeDisambiguation is how long a lone ESC byte is held to see whether it begins
	// a sequence. The buffered channel is checked without waiting first, so this only
	// applies when the next byte has not arrived; a lone escape keypress pays it in
	// full, which is why the window is kept short.
	DefaultEscapeDisambiguation = 10 * time.Millisecond
	DefaultCompactionKeepRecent = 20000
)

// Limits is the configurable subset. Zero means "use the default".
type Limits struct {
	GrepDefaultLimit           int           `json:"grep_default_limit,omitempty"`
	GrepMaxLimit               int           `json:"grep_max_limit,omitempty"`
	GrepMaxLineLength          int           `json:"grep_max_line_length,omitempty"`
	GrepMaxOutputBytes         int           `json:"grep_max_output_bytes,omitempty"`
	GrepMaxFileBytes           int           `json:"grep_max_file_bytes,omitempty"`
	WindowsPerTarget           int           `json:"max_windows_per_target,omitempty"`
	MaxTrackedTasks            int           `json:"max_tracked_tasks,omitempty"`
	MaxSupervisedTasks         int           `json:"max_supervised_tasks,omitempty"`
	TaskRetentionGrace         time.Duration `json:"task_retention_grace,omitempty"`
	AuditTruncationChars       int           `json:"audit_truncation_chars,omitempty"`
	NameMaxLength              int           `json:"agent_name_max_chars,omitempty"`
	SkillDescMaxBytes          int           `json:"skill_desc_max_bytes,omitempty"`
	SkillContentMaxBytes       int           `json:"skill_content_max_bytes,omitempty"`
	CompletionTokenFloor       int           `json:"max_completion_tokens_floor,omitempty"`
	ConsecutiveLimit           int           `json:"repeat_guard_limit,omitempty"`
	MaxOutputLines             int           `json:"max_output_lines,omitempty"`
	MaxOutputBytes             int           `json:"max_output_bytes,omitempty"`
	MaxReadFileBytes           int           `json:"max_read_file_bytes,omitempty"`
	ReadMaxLineLength          int           `json:"read_max_line_length,omitempty"`
	FindMaxResults             int           `json:"find_max_results,omitempty"`
	ListMaxEntries             int           `json:"list_max_entries,omitempty"`
	ListMaxDepth               int           `json:"list_max_depth,omitempty"`
	ParallelToolWorkers        int           `json:"parallel_tool_workers,omitempty"`
	CompactionReserveTokens    int           `json:"compaction_reserve_tokens,omitempty"`
	MCPServerWorkers           int           `json:"mcp_server_workers,omitempty"`
	MCPConnectTimeout          time.Duration `json:"mcp_connect_timeout,omitempty"`
	MCPRequestTimeout          time.Duration `json:"mcp_request_timeout,omitempty"`
	EscapeDisambiguation       time.Duration `json:"escape_disambiguation,omitempty"`
	CompactionKeepRecentTokens int           `json:"compaction_keep_recent_tokens,omitempty"`
	// ReasoningTokenBudgets maps a reasoning effort level to its thinking token
	// budget. A missing or zero key falls back to the compiled default; -1 means
	// "no budget" (unbounded) and is not clamped.
	ReasoningTokenBudgets map[string]int `json:"reasoning_token_budgets,omitempty"`
}

// DefaultReasoningBudgets returns the compiled per-effort thinking budgets.
func DefaultReasoningBudgets() map[string]int {
	return map[string]int{"minimal": 256, "low": 512, "medium": 2048, "high": 8192, "xhigh": 16384, "max": -1}
}

// Spec describes one configurable operational limit, driving defaults,
// clamping, validation, and config editing from a single table.
type Spec struct {
	Field       string
	Name        string
	Description string
	Kind        string // "int" or "duration"
	MinInt      int
	MaxInt      int // 0 means any positive integer
	DefaultInt  int
	MinDur      time.Duration
	MaxDur      time.Duration
	DefaultDur  time.Duration
	GetInt      func(*Limits) int
	SetInt      func(*Limits, int)
	GetDur      func(*Limits) time.Duration
	SetDur      func(*Limits, time.Duration)
}

func intSpec(field, name, desc string, def, minVal, maxVal int, get func(*Limits) int, set func(*Limits, int)) Spec {
	return Spec{Field: field, Name: name, Description: desc, Kind: "int", DefaultInt: def, MinInt: minVal, MaxInt: maxVal, GetInt: get, SetInt: set}
}

func durSpec(field, name, desc string, def, minVal, maxVal time.Duration, get func(*Limits) time.Duration, set func(*Limits, time.Duration)) Spec {
	return Spec{Field: field, Name: name, Description: desc, Kind: "duration", DefaultDur: def, MinDur: minVal, MaxDur: maxVal, GetDur: get, SetDur: set}
}

var limitSpecs = []Spec{
	// Concurrency and tasks
	intSpec("parallel_tool_workers", "parallel tool workers", "Max concurrent tool workers", DefaultParallelWorkers, 1, AbsoluteMaxParallelWorkers,
		func(l *Limits) int { return l.ParallelToolWorkers }, func(l *Limits, v int) { l.ParallelToolWorkers = v }),
	intSpec("max_tracked_tasks", "max tracked tasks", "Max background tasks retained in the registry", DefaultMaxTrackedTasks, 1, AbsoluteMaxTrackedTasks,
		func(l *Limits) int { return l.MaxTrackedTasks }, func(l *Limits, v int) { l.MaxTrackedTasks = v }),
	intSpec("max_supervised_tasks", "max supervised tasks", "Max supervised tasks retained", DefaultSupervisedTasks, 1, AbsoluteMaxTrackedTasks,
		func(l *Limits) int { return l.MaxSupervisedTasks }, func(l *Limits, v int) { l.MaxSupervisedTasks = v }),
	durSpec("task_retention_grace", "task retention grace", "Retention grace period for finished tasks", DefaultTaskRetentionGrace, DefaultTaskRetentionGrace, AbsoluteMaxTaskRetention,
		func(l *Limits) time.Duration { return l.TaskRetentionGrace }, func(l *Limits, v time.Duration) { l.TaskRetentionGrace = v }),
	intSpec("repeat_guard_limit", "repeat guard limit (limit)", "Repetition guard consecutive streak ceiling", DefaultConsecutiveLimit, AbsoluteMinConsecutiveLimit, AbsoluteMaxConsecutiveLimit,
		func(l *Limits) int { return l.ConsecutiveLimit }, func(l *Limits, v int) { l.ConsecutiveLimit = v }),

	// Tool output and file reading
	intSpec("max_output_lines", "max output lines", "Max tool output lines before truncation", DefaultToolOutputLines, 1, AbsoluteMaxToolOutputLines,
		func(l *Limits) int { return l.MaxOutputLines }, func(l *Limits, v int) { l.MaxOutputLines = v }),
	intSpec("max_output_bytes", "max output bytes", "Max tool output bytes before truncation", DefaultToolOutputBytes, 1, AbsoluteMaxToolOutputBytes,
		func(l *Limits) int { return l.MaxOutputBytes }, func(l *Limits, v int) { l.MaxOutputBytes = v }),
	intSpec("max_read_file_bytes", "max read file bytes", "Max bytes read from a single file", DefaultReadFileBytes, 1, AbsoluteMaxReadFileBytes,
		func(l *Limits) int { return l.MaxReadFileBytes }, func(l *Limits, v int) { l.MaxReadFileBytes = v }),
	intSpec("read_max_line_length", "read max line length", "Max characters per line returned by read", DefaultReadLineLength, 1, AbsoluteMaxLineLength,
		func(l *Limits) int { return l.ReadMaxLineLength }, func(l *Limits, v int) { l.ReadMaxLineLength = v }),
	intSpec("max_windows_per_target", "max windows per target", "Max tracked read windows per file", DefaultWindowsPerTarget, 1, AbsoluteMaxWindowsPerTarget,
		func(l *Limits) int { return l.WindowsPerTarget }, func(l *Limits, v int) { l.WindowsPerTarget = v }),

	// Search and directory listing
	intSpec("grep_default_limit", "grep default limit", "Default max grep matches per call", DefaultGrepDefaultLimit, 1, AbsoluteMaxGrepLimit,
		func(l *Limits) int { return l.GrepDefaultLimit }, func(l *Limits, v int) { l.GrepDefaultLimit = v }),
	intSpec("grep_max_limit", "grep max limit", "Hard ceiling on grep matches per call", DefaultGrepMaxLimit, 1, AbsoluteMaxGrepLimit,
		func(l *Limits) int { return l.GrepMaxLimit }, func(l *Limits, v int) { l.GrepMaxLimit = v }),
	intSpec("grep_max_line_length", "grep max line length", "Max characters per grep match line", DefaultGrepLineLength, 1, AbsoluteMaxLineLength,
		func(l *Limits) int { return l.GrepMaxLineLength }, func(l *Limits, v int) { l.GrepMaxLineLength = v }),
	intSpec("grep_max_output_bytes", "grep max output bytes", "Max total grep output bytes", DefaultGrepOutputBytes, 1, AbsoluteMaxGrepOutputBytes,
		func(l *Limits) int { return l.GrepMaxOutputBytes }, func(l *Limits, v int) { l.GrepMaxOutputBytes = v }),
	intSpec("grep_max_file_bytes", "grep max file bytes", "Max single file size scanned by grep", DefaultGrepFileBytes, 1, AbsoluteMaxGrepFileBytes,
		func(l *Limits) int { return l.GrepMaxFileBytes }, func(l *Limits, v int) { l.GrepMaxFileBytes = v }),
	intSpec("find_max_results", "find max results", "Max matches returned by find_files", DefaultFindLimit, 1, AbsoluteMaxFindResults,
		func(l *Limits) int { return l.FindMaxResults }, func(l *Limits, v int) { l.FindMaxResults = v }),
	intSpec("list_max_entries", "list max entries", "Max entries returned by list_directory", DefaultListEntries, 1, AbsoluteMaxListEntries,
		func(l *Limits) int { return l.ListMaxEntries }, func(l *Limits, v int) { l.ListMaxEntries = v }),
	intSpec("list_max_depth", "list max depth", "Max traversal depth for list_directory", DefaultListDepth, 1, AbsoluteMaxListDepth,
		func(l *Limits) int { return l.ListMaxDepth }, func(l *Limits, v int) { l.ListMaxDepth = v }),

	// Compaction and completion budgets
	intSpec("compaction_reserve_tokens", "compaction reserve tokens", "Tokens reserved for compaction summary generation", DefaultCompactionReserve, 1, AbsoluteMaxCompactionTokens,
		func(l *Limits) int { return l.CompactionReserveTokens }, func(l *Limits, v int) { l.CompactionReserveTokens = v }),
	intSpec("compaction_keep_recent_tokens", "compaction keep recent tokens", "Recent token budget retained verbatim after compaction", DefaultCompactionKeepRecent, 1, AbsoluteMaxCompactionTokens,
		func(l *Limits) int { return l.CompactionKeepRecentTokens }, func(l *Limits, v int) { l.CompactionKeepRecentTokens = v }),
	intSpec("max_completion_tokens_floor", "completion token floor", "Minimum completion token allocation floor", DefaultCompletionTokenFloor, 1, AbsoluteMaxCompletionFloor,
		func(l *Limits) int { return l.CompletionTokenFloor }, func(l *Limits, v int) { l.CompletionTokenFloor = v }),

	// Skills, audit, and naming
	intSpec("skill_desc_max_bytes", "skill desc max bytes", "Max skill description length in bytes", DefaultSkillDescBytes, 1, AbsoluteMaxSkillDescBytes,
		func(l *Limits) int { return l.SkillDescMaxBytes }, func(l *Limits, v int) { l.SkillDescMaxBytes = v }),
	intSpec("skill_content_max_bytes", "skill content max bytes", "Max skill instruction body size in bytes", DefaultSkillContentBytes, 1, AbsoluteMaxSkillContentBytes,
		func(l *Limits) int { return l.SkillContentMaxBytes }, func(l *Limits, v int) { l.SkillContentMaxBytes = v }),
	intSpec("agent_name_max_chars", "identifier max chars", "Max length of a normalized skill/identifier name", DefaultNameMaxLength, 1, AbsoluteMaxNameLength,
		func(l *Limits) int { return l.NameMaxLength }, func(l *Limits, v int) { l.NameMaxLength = v }),
	intSpec("audit_truncation_chars", "audit truncation chars", "Max characters kept per audit log entry", DefaultAuditTruncationChars, 1, 0,
		func(l *Limits) int { return l.AuditTruncationChars }, func(l *Limits, v int) { l.AuditTruncationChars = v }),

	// MCP and terminal timing
	intSpec("mcp_server_workers", "MCP server workers", "Concurrent MCP startup workers", DefaultMCPServerWorkers, 1, AbsoluteMaxMCPServerWorkers,
		func(l *Limits) int { return l.MCPServerWorkers }, func(l *Limits, v int) { l.MCPServerWorkers = v }),
	durSpec("mcp_connect_timeout", "MCP connect timeout", "Timeout for initial MCP SSE endpoint and headers", DefaultMCPConnectTimeout, 100*time.Millisecond, AbsoluteMaxMCPConnectTimeout,
		func(l *Limits) time.Duration { return l.MCPConnectTimeout }, func(l *Limits, v time.Duration) { l.MCPConnectTimeout = v }),
	durSpec("mcp_request_timeout", "MCP request timeout", "Timeout for a single MCP JSON-RPC request", DefaultMCPRequestTimeout, time.Second, AbsoluteMaxMCPRequestTimeout,
		func(l *Limits) time.Duration { return l.MCPRequestTimeout }, func(l *Limits, v time.Duration) { l.MCPRequestTimeout = v }),
	durSpec("escape_disambiguation", "escape disambiguation", "Wait window distinguishing lone Esc from ANSI sequences", DefaultEscapeDisambiguation, time.Millisecond, AbsoluteMaxEscapeDisambiguation,
		func(l *Limits) time.Duration { return l.EscapeDisambiguation }, func(l *Limits, v time.Duration) { l.EscapeDisambiguation = v }),
}

// Specs returns a copy of all scalar operational limit specifications in display order.
func Specs() []Spec {
	out := make([]Spec, len(limitSpecs))
	copy(out, limitSpecs)
	return out
}

// Defaults returns the compiled defaults.
func Defaults() Limits {
	out := Limits{ReasoningTokenBudgets: DefaultReasoningBudgets()}
	for _, s := range limitSpecs {
		if s.Kind == "duration" {
			s.SetDur(&out, s.DefaultDur)
		} else {
			s.SetInt(&out, s.DefaultInt)
		}
	}
	return out
}

// Resolve layers non-zero overrides over defaults and clamps every value to its
// safety ceiling. A value below 1 is ignored (default wins), which also keeps
// guards from being turned off entirely.
func Resolve(overrides Limits) Limits {
	out := Defaults()
	for _, s := range limitSpecs {
		if s.Kind == "duration" {
			if d := s.GetDur(&overrides); d > 0 {
				s.SetDur(&out, clampDuration(d, s.MinDur, s.MaxDur))
			}
			continue
		}
		if v := s.GetInt(&overrides); v > 0 {
			if s.MaxInt > 0 {
				v = clamp(v, s.MinInt, s.MaxInt)
			} else if v < s.MinInt {
				v = s.MinInt
			}
			s.SetInt(&out, v)
		}
	}
	// A default above the max is meaningless: lower the default rather than
	// silently raising the requested max.
	if out.GrepDefaultLimit > out.GrepMaxLimit {
		out.GrepDefaultLimit = out.GrepMaxLimit
	}
	for k, v := range overrides.ReasoningTokenBudgets {
		if v == 0 {
			continue
		}
		if v > 0 {
			v = clamp(v, 1, AbsoluteMaxReasoningBudget)
		}
		out.ReasoningTokenBudgets[k] = v
	}
	return out
}

func clamp(v, min, max int) int {
	if v < min {
		return min
	}
	if v > max {
		return max
	}
	return v
}

func clampDuration(d, min, max time.Duration) time.Duration {
	if d < min {
		return min
	}
	if d > max {
		return max
	}
	return d
}

var (
	limitsMu sync.RWMutex
	Master   = Defaults()
)

func cloneLimits(l Limits) Limits {
	if l.ReasoningTokenBudgets != nil {
		budgets := make(map[string]int, len(l.ReasoningTokenBudgets))
		maps.Copy(budgets, l.ReasoningTokenBudgets)
		l.ReasoningTokenBudgets = budgets
	}
	return l
}

// Current returns a thread-safe snapshot of the live resolved limits.
func Current() Limits {
	limitsMu.RLock()
	defer limitsMu.RUnlock()
	return cloneLimits(Master)
}

// Set installs a resolved set as the live limits.
func Set(l Limits) {
	resolved := Resolve(l)
	limitsMu.Lock()
	Master = resolved
	limitsMu.Unlock()
}

func WindowsPerTarget() int {
	limitsMu.RLock()
	defer limitsMu.RUnlock()
	return Master.WindowsPerTarget
}

func MaxSupervisedTasks() int {
	limitsMu.RLock()
	defer limitsMu.RUnlock()
	return Master.MaxSupervisedTasks
}

func TaskRetentionGrace() time.Duration {
	limitsMu.RLock()
	defer limitsMu.RUnlock()
	return Master.TaskRetentionGrace
}

func AuditTruncationChars() int {
	limitsMu.RLock()
	defer limitsMu.RUnlock()
	return Master.AuditTruncationChars
}

func NameMaxLength() int {
	limitsMu.RLock()
	defer limitsMu.RUnlock()
	return Master.NameMaxLength
}

func SkillDescMaxBytes() int {
	limitsMu.RLock()
	defer limitsMu.RUnlock()
	return Master.SkillDescMaxBytes
}

func SkillContentMaxBytes() int {
	limitsMu.RLock()
	defer limitsMu.RUnlock()
	return Master.SkillContentMaxBytes
}

func ConsecutiveLimit() int {
	limitsMu.RLock()
	defer limitsMu.RUnlock()
	return Master.ConsecutiveLimit
}

func MaxOutputLines() int {
	limitsMu.RLock()
	defer limitsMu.RUnlock()
	return Master.MaxOutputLines
}

func MaxOutputBytes() int {
	limitsMu.RLock()
	defer limitsMu.RUnlock()
	return Master.MaxOutputBytes
}

func ListMaxEntries() int {
	limitsMu.RLock()
	defer limitsMu.RUnlock()
	return Master.ListMaxEntries
}

func ListMaxDepth() int {
	limitsMu.RLock()
	defer limitsMu.RUnlock()
	return Master.ListMaxDepth
}

func CompactionReserveTokens() int {
	limitsMu.RLock()
	defer limitsMu.RUnlock()
	return Master.CompactionReserveTokens
}

func CompactionKeepRecentTokens() int {
	limitsMu.RLock()
	defer limitsMu.RUnlock()
	return Master.CompactionKeepRecentTokens
}

func MCPRequestTimeout() time.Duration {
	limitsMu.RLock()
	defer limitsMu.RUnlock()
	return Master.MCPRequestTimeout
}

func EscapeDisambiguation() time.Duration {
	limitsMu.RLock()
	defer limitsMu.RUnlock()
	return Master.EscapeDisambiguation
}

// ConsecutiveLimitClamped applies the guard safety bounds to a raw value, so a
// caller that still reads a top-level config field cannot disable the guard.
func ConsecutiveLimitClamped(v int) int {
	if v <= 0 {
		return ConsecutiveLimit()
	}
	return clamp(v, AbsoluteMinConsecutiveLimit, AbsoluteMaxConsecutiveLimit)
}

// ReasoningBudget returns the thinking token budget for an effort level. -1
// means unbounded. Unknown levels fall back to the low default.
func ReasoningBudget(effort string) int {
	limitsMu.RLock()
	v, ok := Master.ReasoningTokenBudgets[effort]
	limitsMu.RUnlock()
	if ok && v != 0 {
		return v
	}
	return DefaultReasoningBudgets()["low"]
}
