package agent

import (
	"context"
	"time"

	"github.com/gni/loop/pkg/db"
)

func (a *Agent) debugLogger() *DebugLogger {
	if a == nil {
		return nil
	}
	a.stateMu.Lock()
	dl := a.DebugLogger
	a.stateMu.Unlock()
	return dl
}

// DebugLogPayloadsEnabled reports whether full API wire JSON and payload logging is active.
func (a *Agent) DebugLogPayloadsEnabled() bool {
	if dl := a.debugLogger(); dl != nil {
		return dl.IncludePayloads()
	}
	if a != nil {
		a.LLMProviderMu.RLock()
		cfgEnabled := a.Config != nil && a.Config.DebugLogPayloads
		a.LLMProviderMu.RUnlock()
		return ResolveDebugPayloads(cfgEnabled)
	}
	return ResolveDebugPayloads(false)
}

// DebugLogError records a persistence/config error that would otherwise be discarded.
func (a *Agent) DebugLogError(sessionID, op string, err error) {
	if dl := a.debugLogger(); dl != nil && err != nil {
		dl.LogError(sessionID, op, err)
	}
}

// GetDebugLogPath returns the file path of the debug log if enabled.
func (a *Agent) GetDebugLogPath() string {
	if dl := a.debugLogger(); dl != nil {
		return dl.FilePath()
	}
	return ""
}

// DebugLogUserCommand records a submitted prompt to the debug log.
func (a *Agent) DebugLogUserCommand(sessionID, prompt string) {
	if dl := a.debugLogger(); dl != nil {
		dl.LogUserCommand(sessionID, prompt)
	}
}

// DebugLogLLMRequest records outgoing messages and tools payload metadata to the debug log.
func (a *Agent) DebugLogLLMRequest(ctx context.Context, sessionID string, iter int, model, endpoint string, messages []db.Message, allowlist []string) {
	if dl := a.debugLogger(); dl != nil {
		dl.LogLLMRequest(sessionID, iter, model, endpoint, messages, a.inferenceTools(ctx, allowlist))
	}
}

// DebugLogLLMResponse records the LLM completion and proposed tool calls.
func (a *Agent) DebugLogLLMResponse(sessionID string, iter int, msg *db.Message, duration time.Duration) {
	if dl := a.debugLogger(); dl != nil {
		dl.LogLLMResponse(sessionID, iter, msg, duration)
	}
}

// DebugLogToolExecution records tool execution input, output, errors, and re-read detection.
func (a *Agent) DebugLogToolExecution(sessionID string, iter int, toolName string, arguments string, output string, err error, duration time.Duration) {
	if dl := a.debugLogger(); dl != nil {
		dl.LogToolExecution(sessionID, iter, toolName, arguments, output, err, duration)
	}
}

// DebugLogRepetition records repetition circuit breaker warnings to the debug log.
func (a *Agent) DebugLogRepetition(sessionID string, toolName string, arguments string, count int, detail string) {
	if dl := a.debugLogger(); dl != nil {
		dl.LogRepetition(sessionID, toolName, arguments, count, detail)
	}
}
