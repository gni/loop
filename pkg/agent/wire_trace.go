package agent

import (
	"maps"
	"net/http"
	"strings"
	"sync"
	"time"

	"loop/pkg/db"
)

const maxRetainedWireExchanges = 8

// WireResponseSnapshot captures a concise, thread-safe snapshot of the parsed
// assistant response associated with a wire HTTP exchange.
type WireResponseSnapshot struct {
	Content          string
	ReasoningContent string
	StopReason       string
	ToolCalls        []db.ToolCall
	PromptTokens     int
	CompletionTokens int
	CacheReadTokens  int
	CacheWriteTokens int
}

// WireExchange stores the exact HTTP wire request (redacted URL and headers,
// byte-for-byte JSON body) and outcome for one inference call.
type WireExchange struct {
	ID           int
	Timestamp    time.Time
	API          string
	Model        string
	Method       string
	URL          string
	Headers      map[string]string
	Body         []byte
	StatusCode   int
	Duration     time.Duration
	Error        string
	ErrorBody    string
	RawToolCalls []db.ToolCall
	Response     *WireResponseSnapshot
}

func cloneWireExchange(ex WireExchange) WireExchange {
	out := ex
	out.Headers = maps.Clone(ex.Headers)
	if ex.Body != nil {
		out.Body = append([]byte(nil), ex.Body...)
	}
	if ex.RawToolCalls != nil {
		out.RawToolCalls = append([]db.ToolCall(nil), ex.RawToolCalls...)
	}
	if ex.Response != nil {
		respCopy := *ex.Response
		if ex.Response.ToolCalls != nil {
			respCopy.ToolCalls = append([]db.ToolCall(nil), ex.Response.ToolCalls...)
		}
		out.Response = &respCopy
	}
	return out
}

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

type wireTraceState struct {
	wireMu        sync.Mutex
	wireNextID    int
	wireExchanges []WireExchange
}

// BeginWireExchange records an outgoing API wire request in memory (bounded
// ring buffer) and forwards it to DebugLogger when enabled.
func (a *Agent) BeginWireExchange(ex WireExchange) int {
	if a == nil {
		return 0
	}
	stored := cloneWireExchange(ex)
	if stored.Timestamp.IsZero() {
		stored.Timestamp = time.Now()
	}

	a.wireMu.Lock()
	a.wireNextID++
	stored.ID = a.wireNextID
	if len(a.wireExchanges) >= maxRetainedWireExchanges {
		copy(a.wireExchanges, a.wireExchanges[1:])
		a.wireExchanges[len(a.wireExchanges)-1] = stored
	} else {
		a.wireExchanges = append(a.wireExchanges, stored)
	}
	id := stored.ID
	a.wireMu.Unlock()

	if dl := a.debugLogger(); dl != nil {
		dl.LogWireRequest(stored)
	}
	return id
}

// RecordWireRawToolCalls stores the raw tool calls assembled directly from the
// server stream before client-side bleed sanitization or canonicalization.
func (a *Agent) RecordWireRawToolCalls(id int, calls []db.ToolCall) {
	if a == nil || id <= 0 || len(calls) == 0 {
		return
	}
	copied := append([]db.ToolCall(nil), calls...)
	a.wireMu.Lock()
	for i := len(a.wireExchanges) - 1; i >= 0; i-- {
		if a.wireExchanges[i].ID == id {
			a.wireExchanges[i].RawToolCalls = copied
			break
		}
	}
	a.wireMu.Unlock()
}

// FinishWireExchange attaches HTTP status, latency, error details, and parsed
// response metadata to an existing recorded wire request.
func (a *Agent) FinishWireExchange(id int, statusCode int, duration time.Duration, err error, errorBody string, msg *db.Message) {
	if a == nil || id <= 0 {
		return
	}
	var respSnap *WireResponseSnapshot
	if msg != nil {
		respSnap = &WireResponseSnapshot{
			Content:          msg.Content,
			ReasoningContent: msg.ReasoningContent,
			StopReason:       msg.StopReason,
			PromptTokens:     msg.PromptTokens,
			CompletionTokens: msg.CompletionTokens,
			CacheReadTokens:  msg.CacheReadTokens,
			CacheWriteTokens: msg.CacheWriteTokens,
		}
		if len(msg.ToolCalls) > 0 {
			respSnap.ToolCalls = append([]db.ToolCall(nil), msg.ToolCalls...)
		}
	}
	errText := ""
	if err != nil {
		errText = err.Error()
	}

	a.wireMu.Lock()
	for i := len(a.wireExchanges) - 1; i >= 0; i-- {
		if a.wireExchanges[i].ID == id {
			a.wireExchanges[i].StatusCode = statusCode
			a.wireExchanges[i].Duration = duration
			a.wireExchanges[i].Error = errText
			a.wireExchanges[i].ErrorBody = errorBody
			a.wireExchanges[i].Response = respSnap
			break
		}
	}
	a.wireMu.Unlock()

	if dl := a.debugLogger(); dl != nil {
		dl.LogWireResponse(id, statusCode, duration, err, errorBody, msg)
	}
}

// LastWireExchange returns a copy of the most recently dispatched API wire request.
func (a *Agent) LastWireExchange() (WireExchange, bool) {
	if a == nil {
		return WireExchange{}, false
	}
	a.wireMu.Lock()
	defer a.wireMu.Unlock()
	if len(a.wireExchanges) == 0 {
		return WireExchange{}, false
	}
	return cloneWireExchange(a.wireExchanges[len(a.wireExchanges)-1]), true
}

// WireExchangeByID returns a copy of a retained wire exchange by its sequence ID.
func (a *Agent) WireExchangeByID(id int) (WireExchange, bool) {
	if a == nil || id <= 0 {
		return WireExchange{}, false
	}
	a.wireMu.Lock()
	defer a.wireMu.Unlock()
	for i := len(a.wireExchanges) - 1; i >= 0; i-- {
		if a.wireExchanges[i].ID == id {
			return cloneWireExchange(a.wireExchanges[i]), true
		}
	}
	return WireExchange{}, false
}

// WireExchanges returns copies of all retained recent API wire exchanges (oldest first).
func (a *Agent) WireExchanges() []WireExchange {
	if a == nil {
		return nil
	}
	a.wireMu.Lock()
	defer a.wireMu.Unlock()
	out := make([]WireExchange, len(a.wireExchanges))
	for i, ex := range a.wireExchanges {
		out[i] = cloneWireExchange(ex)
	}
	return out
}
