package llm

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/gni/loop/pkg/domain/message"
	"github.com/gni/loop/pkg/transport/sse"
)

// Usage reports token consumption metadata from the LLM provider, including
// prompt-cache read/write counts when the provider reports them.
type Usage struct {
	PromptTokens         int `json:"prompt_tokens"`
	CompletionTokens     int `json:"completion_tokens"`
	InputTokens          int `json:"input_tokens,omitempty"`
	OutputTokens         int `json:"output_tokens,omitempty"`
	TotalTokens          int `json:"total_tokens"`
	CacheReadTokens      int `json:"cache_read_input_tokens,omitempty"`
	CacheWriteTokens     int `json:"cache_creation_input_tokens,omitempty"`
	PromptCacheHitTokens int `json:"prompt_cache_hit_tokens,omitempty"`
	CachedTokens         int `json:"cached_tokens,omitempty"`
	PromptTokensDetails  struct {
		CachedTokens        int `json:"cached_tokens"`
		CacheWriteTokens    int `json:"cache_write_tokens"`
		CacheCreationTokens int `json:"cache_creation_tokens"`
	} `json:"prompt_tokens_details"`
	InputTokensDetails struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"input_tokens_details"`
}

// Timings reports llama.cpp token generation and KV-cache counts.
type Timings struct {
	PromptN    int `json:"prompt_n"`
	CacheN     int `json:"cache_n"`
	PredictedN int `json:"predicted_n"`
}

// ApplyPromptCacheBreakpoints marks the leading system prompt and the latest
// non-system message with ephemeral cache breakpoints so both the static prefix
// and the rolling conversation prefix can be cached. Call this only for
// endpoints that explicitly support cache_control in OpenAI-compatible chat messages.
func ApplyPromptCacheBreakpoints(messages []message.Message) {
	systemMarked := false
	lastTurn := -1
	for i, m := range messages {
		if !systemMarked && m.IsSystem() {
			hash := sha256.Sum256([]byte(m.Content))
			messages[i].CacheControl = []message.CacheBlock{{Type: message.CacheControlEphemeral, Key: fmt.Sprintf("%x", hash[:])}}
			systemMarked = true
			continue
		}
		if !m.IsSystem() {
			lastTurn = i
		}
	}
	if lastTurn >= 0 {
		hash := sha256.Sum256([]byte(messages[lastTurn].Content))
		messages[lastTurn].CacheControl = []message.CacheBlock{{Type: message.CacheControlEphemeral, Key: fmt.Sprintf("%x", hash[:])}}
	}
}

// ToolCallDelta represents incremental tool call fragments streamed by the model.
type ToolCallDelta = message.ToolCall

// Delta holds content or reasoning deltas in a streaming chunk.
type Delta struct {
	Role             string          `json:"role,omitempty"`
	Content          string          `json:"content,omitempty"`
	ReasoningContent string          `json:"reasoning_content,omitempty"`
	ToolCalls        []ToolCallDelta `json:"tool_calls,omitempty"`
}

// Choice represents a single completion choice candidate.
type Choice struct {
	Index        int    `json:"index"`
	Delta        Delta  `json:"delta"`
	FinishReason string `json:"finish_reason,omitempty"`
}

// RawStreamChunk models an OpenAI-compatible SSE chunk payload.
type RawStreamChunk struct {
	ID      string          `json:"id"`
	Object  string          `json:"object"`
	Created int64           `json:"created"`
	Model   string          `json:"model"`
	Choices []Choice        `json:"choices"`
	Usage   *Usage          `json:"usage,omitempty"`
	Timings *Timings        `json:"timings,omitempty"`
	Error   json.RawMessage `json:"error,omitempty"`
}

// StreamReader consumes and parses SSE data streams.
type StreamReader struct {
	reader     *sse.Reader
	OnActivity func()
	eof        bool
	Complete   bool
}

// NewStreamReader wraps an io.Reader into an SSE stream parser.
func NewStreamReader(r io.Reader) *StreamReader {
	return &StreamReader{reader: sse.NewLimitedReader(r, 128<<20)}
}

// ReadNextChunk reads lines until the next valid data chunk or EOF/[DONE].
// Returns (chunk, isDone, error).
func (sr *StreamReader) ReadNextChunk(ctx context.Context) (*RawStreamChunk, bool, error) {
	for {
		select {
		case <-ctx.Done():
			return nil, false, ctx.Err()
		default:
		}
		if sr.eof {
			return nil, true, nil
		}

		sr.reader.OnActivity = sr.OnActivity
		packet, err := sr.reader.Read(ctx)
		if err == io.EOF {
			sr.eof = true
			return nil, true, nil
		}
		if err != nil {
			return nil, false, fmt.Errorf("error reading stream: %w", err)
		}
		data := strings.TrimSpace(packet.Data)
		if data == "[DONE]" {
			sr.Complete = true
			return nil, true, nil
		}
		if data == "" {
			continue
		}

		var chunk RawStreamChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			return nil, false, fmt.Errorf("invalid stream data: %w", err)
		}

		return &chunk, false, nil
	}
}
