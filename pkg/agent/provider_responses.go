package agent

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/gni/loop/pkg/domain/message"
	transport "github.com/gni/loop/pkg/transport/http"
)

type responsesProtocol struct{}

type responsesEvent struct {
	Type        string          `json:"type"`
	Code        string          `json:"code"`
	Message     string          `json:"message"`
	OutputIndex int             `json:"output_index"`
	ItemID      string          `json:"item_id"`
	Arguments   string          `json:"arguments"`
	Delta       json.RawMessage `json:"delta"`
	Item        nativeItem      `json:"item"`
	Response    struct {
		Status            string       `json:"status"`
		Usage             nativeUsage  `json:"usage"`
		Output            []nativeItem `json:"output"`
		IncompleteDetails struct {
			Reason string `json:"reason"`
		} `json:"incomplete_details"`
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	} `json:"response"`
	Error *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

type responsesContentPart struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	ImageURL string `json:"image_url,omitempty"`
}

type responsesInputItem struct {
	Role      string                 `json:"role,omitempty"`
	Content   []responsesContentPart `json:"content,omitempty"`
	Type      string                 `json:"type,omitempty"`
	CallID    string                 `json:"call_id,omitempty"`
	Name      string                 `json:"name,omitempty"`
	Arguments string                 `json:"arguments,omitempty"`
	Output    any                    `json:"output,omitempty"`
}

type responsesTool struct {
	Type        string `json:"type"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Parameters  any    `json:"parameters"`
	Strict      bool   `json:"strict"`
}

type responsesReasoning struct {
	Effort string `json:"effort"`
}

type responsesRequest struct {
	Model           string               `json:"model"`
	Stream          bool                 `json:"stream"`
	Input           []responsesInputItem `json:"input"`
	Instructions    string               `json:"instructions"`
	MaxOutputTokens int                  `json:"max_output_tokens"`
	Store           bool                 `json:"store"`
	Tools           []responsesTool      `json:"tools,omitempty"`
	Reasoning       *responsesReasoning  `json:"reasoning,omitempty"`
}

func (responsesProtocol) buildRequest(p *OpenAICompatibleProvider, in nativeRequestInput) (string, any, error) {
	var turns []responsesInputItem
	for _, msg := range in.history {
		if msg.Role == "tool" {
			var output any = msg.Content
			if images := responsesBlockParts(msg.ContentBlocks, "input_text"); len(images) > 0 {
				parts := make([]responsesContentPart, 0, len(images)+1)
				if msg.Content != "" {
					parts = append(parts, responsesContentPart{Type: "input_text", Text: msg.Content})
				}
				output = append(parts, images...)
			}
			turns = append(turns, responsesInputItem{Type: "function_call_output", CallID: msg.ToolCallID, Output: output})
			continue
		}
		parts := make([]responsesContentPart, 0)
		kind := "input_text"
		if msg.Role == "assistant" {
			kind = "output_text"
		}
		if msg.Content != "" {
			parts = append(parts, responsesContentPart{Type: kind, Text: msg.Content})
		}
		parts = append(parts, responsesBlockParts(msg.ContentBlocks, kind)...)
		if len(parts) > 0 {
			turns = append(turns, responsesInputItem{Role: msg.Role, Content: parts})
		}
		for _, call := range msg.ToolCalls {
			turns = append(turns, responsesInputItem{Type: "function_call", CallID: call.ID, Name: call.Function.Name, Arguments: call.Function.Arguments})
		}
	}
	if len(turns) > 0 && turns[0].Role != "user" {
		turns = append([]responsesInputItem{{
			Role:    "user",
			Content: []responsesContentPart{{Type: "input_text", Text: message.OmittedContextPlaceholder}},
		}}, turns...)
	}

	definitions := make([]responsesTool, 0, len(in.tools))
	for _, definition := range in.tools {
		fn := definition.Function
		definitions = append(definitions, responsesTool{
			Type:        "function",
			Name:        fn.Name,
			Description: fn.Description,
			Parameters:  fn.Parameters,
			Strict:      false,
		})
	}

	payload := responsesRequest{
		Model:           in.modelName,
		Stream:          true,
		Input:           turns,
		Instructions:    strings.Join(in.system, "\n\n"),
		MaxOutputTokens: in.maxTokens,
		Store:           false,
	}
	if len(definitions) > 0 {
		payload.Tools = definitions
	}
	if effort := normalizedReasoningEffort(p.Config); effort != "" && effort != "off" && effort != "none" {
		if effort == "max" {
			effort = "high"
		}
		payload.Reasoning = &responsesReasoning{Effort: effort}
	} else if in.hasReasoningCap && in.canDisableReasoning {
		// A missing reasoning field allows the backend to use its default.
		payload.Reasoning = &responsesReasoning{Effort: "none"}
	}

	base := in.base
	if strings.HasSuffix(base, "/responses") {
		return base, payload, nil
	}
	if !transport.HasAPIVersionSuffix(base) {
		base += "/v1"
	}
	return base + "/responses", payload, nil
}

func (responsesProtocol) handleEvent(s *nativeStreamState, data []byte) (bool, error) {
	var event responsesEvent
	if err := json.Unmarshal(data, &event); err != nil {
		return false, fmt.Errorf("invalid provider event: %w", err)
	}
	if event.Error != nil {
		return false, fmt.Errorf("provider error: %s", transport.RedactDiagnostic(event.Error.Message))
	}

	var delta string
	switch event.Type {
	case "response.output_text.delta", "response.reasoning_summary_text.delta", "response.reasoning_text.delta", "response.function_call_arguments.delta":
		if string(event.Delta) == "null" || len(event.Delta) == 0 {
			return false, fmt.Errorf("missing delta for provider event %q", event.Type)
		}
		if err := json.Unmarshal(event.Delta, &delta); err != nil {
			return false, fmt.Errorf("invalid delta for provider event %q: %w", event.Type, err)
		}
	}

	switch event.Type {
	case "response.output_text.delta":
		s.emit("text", delta)
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
		s.emit("reasoning", delta)
	case "response.output_item.added":
		if event.Item.Type == "function_call" {
			s.setCall(event.OutputIndex, event.Item)
		}
	case "response.function_call_arguments.delta":
		if err := s.budget.add(delta); err != nil {
			return false, err
		}
		index, ok := s.itemIndexes[event.ItemID]
		if !ok {
			return false, fmt.Errorf("arguments for unknown tool call")
		}
		s.emitToolCallDelta(index, delta)
	case "response.function_call_arguments.done":
		index, ok := s.itemIndexes[event.ItemID]
		if !ok {
			return false, fmt.Errorf("arguments for unknown tool call")
		}
		prevLen := 0
		if buf := s.argumentBuffers[index]; buf != nil {
			prevLen = buf.Len()
		}
		if len(event.Arguments) > prevLen {
			if err := s.budget.add(event.Arguments[prevLen:]); err != nil {
				return false, err
			}
		}
		s.argumentBuffers.replace(index, event.Arguments)
	case "error":
		msg := transport.RedactDiagnostic(event.Message)
		if event.Code != "" && msg != "" {
			return false, fmt.Errorf("provider error (%s): %s", transport.RedactDiagnostic(event.Code), msg)
		}
		if msg != "" {
			return false, fmt.Errorf("provider error: %s", msg)
		}
		if event.Code != "" {
			return false, fmt.Errorf("provider error (%s)", transport.RedactDiagnostic(event.Code))
		}
		return false, fmt.Errorf("provider error")
	case "response.completed":
		s.applyUsage(event.Response.Usage)
		if status := event.Response.Status; status != "" && status != "completed" {
			return false, fmt.Errorf("provider completion reported status %q: %w", status, ErrIncompleteResponse)
		}
		s.complete = true
		s.finish = "stop"
		return true, nil
	case "response.incomplete":
		s.applyUsage(event.Response.Usage)
		s.result.StopReason = event.Response.IncompleteDetails.Reason
		if s.result.StopReason == "" {
			s.result.StopReason = "incomplete"
		}
		if s.result.StopReason == "content_filter" {
			return false, fmt.Errorf("provider stopped with incomplete outcome %s", s.result.StopReason)
		}
		if s.result.StopReason == "max_output_tokens" || s.result.StopReason == "max_tokens" || s.result.StopReason == "length" {
			return false, fmt.Errorf("provider stopped with %s: %w", s.result.StopReason, ErrOutputTruncated)
		}
		return false, fmt.Errorf("provider stopped with %s: %w", s.result.StopReason, ErrIncompleteResponse)
	case "response.failed":
		return false, fmt.Errorf("provider response failed: %s", transport.RedactDiagnostic(event.Response.Error.Message))
	}
	return false, nil
}
