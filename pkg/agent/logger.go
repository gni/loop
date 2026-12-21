package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gni/loop/pkg/agent/tool"
	"github.com/gni/loop/pkg/db"
)

// WireExchange describes an outgoing HTTP wire request for debug logging.
type WireExchange struct {
	ID        int
	Timestamp time.Time
	API       string
	Model     string
	Method    string
	URL       string
	Headers   map[string]string
	Body      []byte
}

var wireExchangeSeq atomic.Int64

func isSensitiveHeaderName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	switch lower {
	case "authorization", "proxy-authorization", "x-api-key", "api-key", "x-goog-api-key", "cookie", "set-cookie":
		return true
	}
	for _, needle := range []string{"token", "secret", "apikey", "api-key", "password", "auth"} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

func redactWireHeaders(h http.Header) map[string]string {
	if len(h) == 0 {
		return nil
	}
	out := make(map[string]string, len(h))
	for name, values := range h {
		if isSensitiveHeaderName(name) {
			out[name] = "<redacted>"
			continue
		}
		out[name] = strings.Join(values, ", ")
	}
	return out
}

func (a *Agent) BeginWireExchange(ex WireExchange) int {
	dl := a.debugLogger()
	if dl == nil {
		return 0
	}
	ex.ID = int(wireExchangeSeq.Add(1))
	if ex.Timestamp.IsZero() {
		ex.Timestamp = time.Now()
	}
	dl.LogWireRequest(ex)
	return ex.ID
}

func (a *Agent) FinishWireExchange(id int, statusCode int, duration time.Duration, err error, errorBody string, msg *db.Message) {
	if id <= 0 {
		return
	}
	if dl := a.debugLogger(); dl != nil {
		dl.LogWireResponse(id, statusCode, duration, err, errorBody, msg)
	}
}

// DebugLogger records execution traces to an opt-in file.
// By default it writes metadata only (zero prompts, arguments, outputs, or wire
// JSON bodies on disk). Setting debug_log_payloads=true or LOOP_DEBUG_PAYLOADS=1
// enables full wire API JSON request/response logging with auth headers redacted.
type DebugLogger struct {
	mu              sync.Mutex
	filePath        string
	file            *os.File
	dirty           bool
	includePayloads bool
	fileReadCounts  map[string]int
}

func isDisabledDebugTarget(target string) bool {
	switch strings.ToLower(target) {
	case "off", "none", "false", "disabled", "/dev/null", "null":
		return true
	default:
		return false
	}
}

// ResolveDebugTarget resolves the canonical debug log file path, or "" if disabled.
func ResolveDebugTarget(customPath string) string {
	target := tool.FirstNonEmpty(strings.TrimSpace(customPath), strings.TrimSpace(os.Getenv("LOOP_DEBUG_FILE")))
	if isDisabledDebugTarget(target) || target == "" {
		return ""
	}
	if absTarget, err := filepath.Abs(target); err == nil {
		return absTarget
	}
	return target
}

// ResolveDebugPayloads reports whether full payload and wire JSON logging is
// enabled via config or LOOP_DEBUG_PAYLOADS.
func ResolveDebugPayloads(cfgEnabled bool) bool {
	if cfgEnabled {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("LOOP_DEBUG_PAYLOADS"))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// NewDebugLogger enables metadata-only execution tracing for an explicit target.
// Set debug_log_file or LOOP_DEBUG_FILE to a path to opt in.
func NewDebugLogger(_ string, customPath string) *DebugLogger {
	return NewDebugLoggerWithOptions(customPath, false)
}

// NewDebugLoggerWithOptions opens a debug logger with optional wire JSON and
// payload capture.
func NewDebugLoggerWithOptions(customPath string, includePayloads bool) *DebugLogger {
	logger, err := openDebugLoggerWithOptions(customPath, includePayloads)
	if err != nil {
		fmt.Fprintf(os.Stderr, "debug logging disabled: %v\n", err)
	}
	return logger
}

func openDebugLoggerWithOptions(customPath string, includePayloads bool) (*DebugLogger, error) {
	target := ResolveDebugTarget(customPath)
	if target == "" {
		return nil, nil
	}

	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		return nil, err
	}

	f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return nil, err
	}

	if err := f.Chmod(0600); err != nil {
		_ = f.Close()
		return nil, err
	}
	payloadMode := ResolveDebugPayloads(includePayloads)
	dl := &DebugLogger{
		filePath:        target,
		file:            f,
		includePayloads: payloadMode,
		fileReadCounts:  make(map[string]int),
	}

	modeLine := "Metadata logging only (enable debug_log_payloads=true or LOOP_DEBUG_PAYLOADS=1 for wire API JSON)"
	if payloadMode {
		modeLine = "Full API wire JSON and payload logging enabled (auth headers redacted)"
	}
	if _, err := f.WriteString(fmt.Sprintf("\n%s\n[SESSION START: %s]\n%s\n%s\n", strings.Repeat("=", 80), nowDebugTimestamp(), modeLine, strings.Repeat("=", 80))); err != nil {
		_ = f.Close()
		return nil, err
	}

	return dl, nil
}

func nowDebugTimestamp() string {
	return time.Now().Format("2006-01-02 15:04:05.000")
}

// FilePath returns the absolute path to the debug log file.
func (dl *DebugLogger) FilePath() string {
	if dl == nil {
		return ""
	}
	dl.mu.Lock()
	defer dl.mu.Unlock()
	return dl.filePath
}

// IncludePayloads reports whether full payload and wire JSON logging is active.
func (dl *DebugLogger) IncludePayloads() bool {
	if dl == nil {
		return false
	}
	dl.mu.Lock()
	defer dl.mu.Unlock()
	return dl.includePayloads
}

// SetIncludePayloads switches payload logging mode on an open debug logger.
func (dl *DebugLogger) SetIncludePayloads(enabled bool) {
	if dl == nil {
		return
	}
	resolved := ResolveDebugPayloads(enabled)
	dl.mu.Lock()
	defer dl.mu.Unlock()
	if dl.includePayloads == resolved {
		return
	}
	dl.includePayloads = resolved
	mode := "metadata-only"
	if resolved {
		mode = "full-payloads"
	}
	dl.writeRaw(fmt.Sprintf("[%s] DEBUG MODE CHANGED mode=%s\n", nowDebugTimestamp(), mode))
}

func (dl *DebugLogger) writeRaw(content string) {
	if dl == nil || dl.file == nil {
		return
	}
	if _, err := dl.file.WriteString(content); err == nil {
		dl.dirty = true
	}
}

func (dl *DebugLogger) syncLocked() {
	if dl == nil || dl.file == nil || !dl.dirty {
		return
	}
	_ = dl.file.Sync()
	dl.dirty = false
}

// Flush fsyncs buffered debug log writes when pending.
func (dl *DebugLogger) Flush() {
	if dl == nil {
		return
	}
	dl.mu.Lock()
	defer dl.mu.Unlock()
	dl.syncLocked()
}

func prettyJSONBytes(raw []byte) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, trimmed, "", "  "); err == nil {
		return pretty.String()
	}
	return string(trimmed)
}

// ResetTurnCounts resets per-turn counters (such as file reread trackers).
func (dl *DebugLogger) ResetTurnCounts() {
	if dl == nil {
		return
	}
	dl.mu.Lock()
	defer dl.mu.Unlock()
	dl.fileReadCounts = make(map[string]int)
	dl.syncLocked()
}

// LogUserCommand records a newly submitted prompt or command.
func (dl *DebugLogger) LogUserCommand(sessionID string, prompt string) {
	if dl == nil {
		return
	}
	dl.mu.Lock()
	defer dl.mu.Unlock()
	dl.fileReadCounts = make(map[string]int)
	if !dl.includePayloads {
		dl.writeRaw(fmt.Sprintf("[%s] USER COMMAND session=%s prompt_bytes=%d [content omitted]\n", nowDebugTimestamp(), sessionID, len(prompt)))
		return
	}
	dl.writeRaw(fmt.Sprintf("[%s] USER COMMAND session=%s prompt_bytes=%d\n%s\n", nowDebugTimestamp(), sessionID, len(prompt), prompt))
}

// LogLLMRequest records pre-serialization message and tool counts.
// When debug_log_payloads is enabled, exact wire JSON is logged by LogWireRequest.
func (dl *DebugLogger) LogLLMRequest(sessionID string, iter int, model, endpoint string, messages []db.Message, tools []tool.Tool) {
	if dl == nil {
		return
	}
	dl.mu.Lock()
	defer dl.mu.Unlock()
	var contentBytes, toolCalls int
	for _, m := range messages {
		contentBytes += len(m.Content) + len(m.ReasoningContent)
		toolCalls += len(m.ToolCalls)
	}
	if !dl.includePayloads {
		dl.writeRaw(fmt.Sprintf("[%s] LLM REQUEST session=%s iteration=%d messages=%d content_bytes=%d tool_calls=%d offered_tools=%d [payload omitted]\n", nowDebugTimestamp(), sessionID, iter, len(messages), contentBytes, toolCalls, len(tools)))
		return
	}
	dl.writeRaw(fmt.Sprintf("[%s] LLM REQUEST session=%s iteration=%d model=%s messages=%d content_bytes=%d tool_calls=%d offered_tools=%d\n", nowDebugTimestamp(), sessionID, iter, model, len(messages), contentBytes, toolCalls, len(tools)))
}

// LogWireRequest records the exact HTTP request dispatched to the API endpoint.
func (dl *DebugLogger) LogWireRequest(ex WireExchange) {
	if dl == nil {
		return
	}
	dl.mu.Lock()
	defer dl.mu.Unlock()
	if !dl.includePayloads {
		dl.writeRaw(fmt.Sprintf("[%s] API WIRE REQUEST id=%d api=%s method=%s url=%s body_bytes=%d [payload omitted; enable debug_log_payloads for JSON]\n",
			nowDebugTimestamp(), ex.ID, ex.API, ex.Method, ex.URL, len(ex.Body)))
		return
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "\n%s\n[%s] API WIRE REQUEST id=%d api=%s model=%s %s %s (%d bytes)\n",
		strings.Repeat("-", 80), nowDebugTimestamp(), ex.ID, ex.API, ex.Model, ex.Method, ex.URL, len(ex.Body))
	if len(ex.Headers) > 0 {
		keys := slices.Sorted(maps.Keys(ex.Headers))
		sb.WriteString("Headers:\n")
		for _, k := range keys {
			fmt.Fprintf(&sb, "  %s: %s\n", k, ex.Headers[k])
		}
	}
	sb.WriteString("Body JSON:\n")
	sb.WriteString(prettyJSONBytes(ex.Body))
	sb.WriteString("\n")
	sb.WriteString(strings.Repeat("-", 80))
	sb.WriteString("\n")
	dl.writeRaw(sb.String())
}

// LogWireResponse records HTTP status, latency, server error body, and parsed response.
func (dl *DebugLogger) LogWireResponse(id int, statusCode int, duration time.Duration, err error, errorBody string, msg *db.Message) {
	if dl == nil {
		return
	}
	dl.mu.Lock()
	defer dl.mu.Unlock()
	if !dl.includePayloads {
		errType := "none"
		if err != nil {
			errType = fmt.Sprintf("%T", err)
		}
		dl.writeRaw(fmt.Sprintf("[%s] API WIRE RESPONSE id=%d status=%d duration=%v error_type=%s\n",
			nowDebugTimestamp(), id, statusCode, duration.Round(time.Millisecond), errType))
		return
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "[%s] API WIRE RESPONSE id=%d status=%d duration=%v",
		nowDebugTimestamp(), id, statusCode, duration.Round(time.Millisecond))
	if msg != nil {
		fmt.Fprintf(&sb, " stop_reason=%q prompt_tokens=%d completion_tokens=%d cache_read=%d cache_write=%d tool_calls=%d",
			msg.StopReason, msg.PromptTokens, msg.CompletionTokens, msg.CacheReadTokens, msg.CacheWriteTokens, len(msg.ToolCalls))
	}
	if err != nil {
		fmt.Fprintf(&sb, " error=%q", err.Error())
	}
	sb.WriteString("\n")
	if strings.TrimSpace(errorBody) != "" {
		sb.WriteString("Error Body:\n")
		sb.WriteString(prettyJSONBytes([]byte(errorBody)))
		sb.WriteString("\n")
	}
	dl.writeRaw(sb.String())
}

// LogLLMResponse records the LLM completion response, reasoning thoughts, and proposed tool calls.
func (dl *DebugLogger) LogLLMResponse(sessionID string, iter int, msg *db.Message, duration time.Duration) {
	if dl == nil || msg == nil {
		return
	}
	dl.mu.Lock()
	defer dl.mu.Unlock()
	if !dl.includePayloads {
		dl.writeRaw(fmt.Sprintf("[%s] LLM RESPONSE session=%s iteration=%d duration=%v content_bytes=%d reasoning_bytes=%d tool_calls=%d [content omitted]\n", nowDebugTimestamp(), sessionID, iter, duration.Round(time.Millisecond), len(msg.Content), len(msg.ReasoningContent), len(msg.ToolCalls)))
		return
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "[%s] LLM RESPONSE session=%s iteration=%d duration=%v content_bytes=%d reasoning_bytes=%d tool_calls=%d\n",
		nowDebugTimestamp(), sessionID, iter, duration.Round(time.Millisecond), len(msg.Content), len(msg.ReasoningContent), len(msg.ToolCalls))
	if msg.ReasoningContent != "" {
		fmt.Fprintf(&sb, "Reasoning:\n%s\n", msg.ReasoningContent)
	}
	if msg.Content != "" {
		fmt.Fprintf(&sb, "Content:\n%s\n", msg.Content)
	}
	for i, tc := range msg.ToolCalls {
		fmt.Fprintf(&sb, "ToolCall[%d] id=%s name=%s args=%s\n", i, tc.ID, tc.Function.Name, tc.Function.Arguments)
	}
	dl.writeRaw(sb.String())
}

// LogToolExecution records a function execution with arguments, return result,
// duration, and repetitive file inspection counters.
func (dl *DebugLogger) LogToolExecution(sessionID string, iter int, toolName string, arguments string, output string, err error, duration time.Duration) {
	if dl == nil {
		return
	}
	dl.mu.Lock()
	defer dl.mu.Unlock()
	status := "success"
	if err != nil {
		status = "error"
	}
	if toolName == "read" {
		dl.fileReadCounts["read"]++
	}
	if !dl.includePayloads {
		dl.writeRaw(fmt.Sprintf("[%s] TOOL session=%s iteration=%d tool=%s status=%s duration=%v argument_bytes=%d output_bytes=%d [payload omitted]\n", nowDebugTimestamp(), sessionID, iter, toolName, status, duration.Round(time.Millisecond), len(arguments), len(output)))
		return
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "[%s] TOOL session=%s iteration=%d tool=%s status=%s duration=%v\n",
		nowDebugTimestamp(), sessionID, iter, toolName, status, duration.Round(time.Millisecond))
	fmt.Fprintf(&sb, "  Args: %s\n", arguments)
	if err != nil {
		fmt.Fprintf(&sb, "  Error: %s\n", err.Error())
	}
	if output != "" {
		fmt.Fprintf(&sb, "  Output:\n%s\n", output)
	}
	dl.writeRaw(sb.String())
}

// LogRepetition records an alert when the loop breaker detects repetitive calls.
func (dl *DebugLogger) LogRepetition(sessionID string, toolName string, arguments string, count int, detail string) {
	if dl == nil {
		return
	}
	dl.mu.Lock()
	defer dl.mu.Unlock()
	if !dl.includePayloads {
		dl.writeRaw(fmt.Sprintf("[%s] REPETITION session=%s tool=%s count=%d [arguments and detail omitted]\n", nowDebugTimestamp(), sessionID, toolName, count))
		return
	}
	dl.writeRaw(fmt.Sprintf("[%s] REPETITION session=%s tool=%s count=%d args=%s detail=%s\n", nowDebugTimestamp(), sessionID, toolName, count, arguments, detail))
}

// LogError records a persistence/config-save failure that the caller cannot surface to
// the user, so disk/memory divergence is at least observable in the debug log.
func (dl *DebugLogger) LogError(sessionID string, op string, err error) {
	if dl == nil || err == nil {
		return
	}
	dl.mu.Lock()
	defer dl.mu.Unlock()
	if !dl.includePayloads {
		dl.writeRaw(fmt.Sprintf("[%s] ERROR session=%s operation=%s error_type=%T [message omitted]\n", nowDebugTimestamp(), sessionID, op, err))
		dl.syncLocked()
		return
	}
	dl.writeRaw(fmt.Sprintf("[%s] ERROR session=%s operation=%s error=%q\n", nowDebugTimestamp(), sessionID, op, err.Error()))
	dl.syncLocked()
}

// Close flushes and closes the underlying debug log file.
func (dl *DebugLogger) Close() {
	if dl == nil {
		return
	}
	dl.mu.Lock()
	defer dl.mu.Unlock()
	if dl.file != nil {
		dl.syncLocked()
		_ = dl.file.Close()
		dl.file = nil
	}
}
