package agent

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/gni/loop/pkg/domain/message"
	transport "github.com/gni/loop/pkg/transport/http"
)

type anthropicProtocol struct{}

type anthropicEvent struct {
	Type    string          `json:"type"`
	Index   int             `json:"index"`
	Delta   json.RawMessage `json:"delta"`
	Block   nativeItem      `json:"content_block"`
	Usage   nativeUsage     `json:"usage"`
	Message struct {
		Usage nativeUsage `json:"usage"`
	} `json:"message"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

type anthropicCacheControl struct {
	Type string `json:"type"`
}

type anthropicImageSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type,omitempty"`
	Data      string `json:"data,omitempty"`
	URL       string `json:"url,omitempty"`
}

type anthropicContentBlock struct {
	Type         string                 `json:"type"`
	Text         string                 `json:"text,omitempty"`
	Thinking     string                 `json:"thinking,omitempty"`
	Signature    string                 `json:"signature,omitempty"`
	Source       *anthropicImageSource  `json:"source,omitempty"`
	ID           string                 `json:"id,omitempty"`
	Name         string                 `json:"name,omitempty"`
	Input        map[string]any         `json:"input,omitempty"`
	ToolUseID    string                 `json:"tool_use_id,omitempty"`
	Content      any                    `json:"content,omitempty"`
	IsError      bool                   `json:"is_error,omitempty"`
	CacheControl *anthropicCacheControl `json:"cache_control,omitempty"`
}

type anthropicTurn struct {
	Role    string                  `json:"role"`
	Content []anthropicContentBlock `json:"content"`
}

type anthropicTool struct {
	Name         string                 `json:"name"`
	Description  string                 `json:"description"`
	InputSchema  any                    `json:"input_schema"`
	CacheControl *anthropicCacheControl `json:"cache_control,omitempty"`
}

type anthropicThinking struct {
	Type         string `json:"type"`
	BudgetTokens int    `json:"budget_tokens,omitempty"`
}

type anthropicRequest struct {
	Model     string             `json:"model"`
	Stream    bool               `json:"stream"`
	Messages  []anthropicTurn    `json:"messages"`
	System    any                `json:"system"`
	MaxTokens int                `json:"max_tokens"`
	Thinking  *anthropicThinking `json:"thinking,omitempty"`
	Tools     []anthropicTool    `json:"tools,omitempty"`
}

func anthropicImageBlock(block message.ContentBlock) anthropicContentBlock {
	source := &anthropicImageSource{Type: "base64", MediaType: block.MimeType, Data: block.Data}
	if block.URL != "" {
		source = &anthropicImageSource{Type: "url", URL: block.URL}
	}
	return anthropicContentBlock{Type: "image", Source: source}
}

func (anthropicProtocol) buildRequest(p *OpenAICompatibleProvider, in nativeRequestInput) (string, any, error) {
	var turns []anthropicTurn
	for _, msg := range in.history {
		role := msg.Role
		var content []anthropicContentBlock
		if role == "tool" {
			role = "user"
			var toolContent any = msg.Content
			if len(msg.ContentBlocks) > 0 {
				var blocks []anthropicContentBlock
				if msg.Content != "" {
					blocks = append(blocks, anthropicContentBlock{Type: "text", Text: msg.Content})
				}
				for _, block := range msg.ContentBlocks {
					if block.Type == "image" {
						blocks = append(blocks, anthropicImageBlock(block))
					}
				}
				if len(blocks) > 0 {
					toolContent = blocks
				}
			}
			content = append(content, anthropicContentBlock{Type: "tool_result", ToolUseID: msg.ToolCallID, Content: toolContent, IsError: msg.IsError})
		} else {
			for _, block := range msg.ContentBlocks {
				if block.Type == "thinking" && block.Signature != "" && msg.Provider == p.Config.ActiveProvider && msg.Model == p.Config.Model {
					content = append(content, anthropicContentBlock{Type: "thinking", Thinking: block.Text, Signature: block.Signature})
				}
			}
			if msg.Content != "" {
				content = append(content, anthropicContentBlock{Type: "text", Text: msg.Content})
			}
			for _, block := range msg.ContentBlocks {
				if block.Type == "image" {
					content = append(content, anthropicImageBlock(block))
				} else if block.Type == "text" && block.Text != "" {
					content = append(content, anthropicContentBlock{Type: "text", Text: block.Text})
				}
			}
			for _, call := range msg.ToolCalls {
				var arguments map[string]any
				if err := json.Unmarshal([]byte(call.Function.Arguments), &arguments); err != nil || arguments == nil {
					arguments = map[string]any{"_raw_arguments": call.Function.Arguments}
				}
				content = append(content, anthropicContentBlock{Type: "tool_use", ID: call.ID, Name: call.Function.Name, Input: arguments})
			}
		}
		if len(content) == 0 {
			continue
		}
		if len(turns) > 0 && turns[len(turns)-1].Role == role {
			existing := turns[len(turns)-1].Content
			if role == "assistant" {
				// Anthropic requires thinking blocks to precede non-thinking blocks
				// within an assistant turn when consecutive assistant turns merge.
				var thinkingBlocks, otherBlocks []anthropicContentBlock
				for _, blk := range existing {
					if blk.Type == "thinking" {
						thinkingBlocks = append(thinkingBlocks, blk)
					} else {
						otherBlocks = append(otherBlocks, blk)
					}
				}
				for _, blk := range content {
					if blk.Type == "thinking" {
						thinkingBlocks = append(thinkingBlocks, blk)
					} else {
						otherBlocks = append(otherBlocks, blk)
					}
				}
				turns[len(turns)-1].Content = append(thinkingBlocks, otherBlocks...)
			} else {
				turns[len(turns)-1].Content = append(existing, content...)
			}
		} else {
			turns = append(turns, anthropicTurn{Role: role, Content: content})
		}
	}
	if len(turns) > 0 && turns[0].Role != "user" {
		turns = append([]anthropicTurn{{
			Role:    "user",
			Content: []anthropicContentBlock{{Type: "text", Text: message.OmittedContextPlaceholder}},
		}}, turns...)
	}

	definitions := make([]anthropicTool, 0, len(in.tools))
	for _, definition := range in.tools {
		fn := definition.Function
		definitions = append(definitions, anthropicTool{
			Name:        fn.Name,
			Description: fn.Description,
			InputSchema: fn.Parameters,
		})
	}

	systemText := strings.Join(in.system, "\n\n")
	var systemPayload any = systemText
	if p.Config != nil && p.Config.PromptCacheBreakpoints {
		ephemeral := &anthropicCacheControl{Type: message.CacheControlEphemeral}
		if systemText != "" {
			systemPayload = []anthropicContentBlock{{
				Type:         "text",
				Text:         systemText,
				CacheControl: ephemeral,
			}}
		}
		if len(definitions) > 0 {
			definitions[len(definitions)-1].CacheControl = ephemeral
		}
		if len(turns) > 0 {
			blocks := turns[len(turns)-1].Content
			for i := len(blocks) - 1; i >= 0; i-- {
				if blocks[i].Type != "thinking" {
					blocks[i].CacheControl = ephemeral
					break
				}
			}
		}
	}

	payload := anthropicRequest{
		Model:     in.modelName,
		Stream:    true,
		Messages:  turns,
		System:    systemPayload,
		MaxTokens: in.maxTokens,
	}
	if effort := normalizedReasoningEffort(p.Config); effort == "" || effort == "off" || effort == "none" {
		if in.hasReasoningCap && in.canDisableReasoning {
			// Explicitly disable thinking on models that otherwise enable it by default.
			payload.Thinking = &anthropicThinking{Type: "disabled"}
		}
	} else if in.maxTokens > 1024 {
		budget := p.GetLimits().ReasoningTokenBudgets[effort]
		if budget < 0 {
			budget = in.maxTokens - 1
		} else {
			budget = min(max(budget, 1024), in.maxTokens-1)
		}
		payload.Thinking = &anthropicThinking{Type: "enabled", BudgetTokens: budget}
	}
	if len(definitions) > 0 {
		payload.Tools = definitions
	}

	base := in.base
	if strings.HasSuffix(base, "/messages") {
		return base, payload, nil
	}
	if !transport.HasAPIVersionSuffix(base) {
		base += "/v1"
	}
	return base + "/messages", payload, nil
}

func (anthropicProtocol) handleEvent(s *nativeStreamState, data []byte) (bool, error) {
	var event anthropicEvent
	if err := json.Unmarshal(data, &event); err != nil {
		return false, fmt.Errorf("invalid provider event: %w", err)
	}
	if event.Error != nil {
		return false, fmt.Errorf("provider error: %s", transport.RedactDiagnostic(event.Error.Message))
	}

	var delta struct {
		Type       string `json:"type"`
		Text       string `json:"text"`
		Thinking   string `json:"thinking"`
		Signature  string `json:"signature"`
		JSON       string `json:"partial_json"`
		StopReason string `json:"stop_reason"`
	}
	if len(event.Delta) > 0 {
		if err := json.Unmarshal(event.Delta, &delta); err != nil {
			return false, err
		}
	}

	switch event.Type {
	case "message_start":
		s.applyUsage(event.Message.Usage)
	case "content_block_start":
		if event.Block.Type == "tool_use" {
			s.setCall(event.Index, event.Block)
		}
		if event.Block.Type == "thinking" {
			if event.Index < 0 || len(s.thinking) >= maxResponseToolCalls || s.thinking[event.Index] != nil {
				return false, fmt.Errorf("invalid or excessive provider content blocks")
			}
			s.thinking[event.Index] = &message.ContentBlock{Type: "thinking"}
			s.thinkingText[event.Index], s.thinkingSignatures[event.Index] = &strings.Builder{}, &strings.Builder{}
		}
		if event.Block.Text != "" {
			s.emit("text", event.Block.Text)
		}
	case "content_block_delta":
		switch delta.Type {
		case "text_delta":
			s.emit("text", delta.Text)
		case "thinking_delta":
			s.emit("reasoning", delta.Thinking)
			if s.thinking[event.Index] != nil {
				s.thinkingText[event.Index].WriteString(delta.Thinking)
			}
		case "signature_delta":
			if err := s.budget.add(delta.Signature); err != nil {
				return false, err
			}
			if s.thinking[event.Index] != nil {
				s.thinkingSignatures[event.Index].WriteString(delta.Signature)
			}
		case "input_json_delta":
			if err := s.budget.add(delta.JSON); err != nil {
				return false, err
			}
			if call := s.calls[event.Index]; call != nil {
				s.emitToolCallDelta(event.Index, delta.JSON)
			} else {
				return false, fmt.Errorf("arguments for unknown tool call")
			}
		}
	case "message_delta":
		if delta.StopReason != "" {
			if s.finish != "" && s.finish != delta.StopReason {
				return false, fmt.Errorf("provider changed stop reason from %q to %q: %w", s.finish, delta.StopReason, ErrIncompleteResponse)
			}
			s.finish = delta.StopReason
		}
		s.applyUsage(event.Usage)
	case "message_stop":
		s.complete = true
		return true, nil
	}
	return false, nil
}
