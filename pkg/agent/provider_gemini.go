package agent

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/gni/loop/pkg/domain/message"
	transport "github.com/gni/loop/pkg/transport/http"
)

type geminiProtocol struct{}

type geminiPart struct {
	Type         string `json:"type"`
	Text         string `json:"text"`
	Thinking     bool   `json:"thought"`
	Signature    string `json:"thoughtSignature"`
	FunctionCall *struct {
		ID        string          `json:"id"`
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"args"`
	} `json:"functionCall"`
}

type geminiEvent struct {
	Candidates []struct {
		Content struct {
			Parts []geminiPart `json:"parts"`
		} `json:"content"`
		FinishReason string `json:"finishReason"`
	} `json:"candidates"`
	UsageMetadata struct {
		Input    int `json:"promptTokenCount"`
		Output   int `json:"candidatesTokenCount"`
		Cached   int `json:"cachedContentTokenCount"`
		Thinking int `json:"thoughtsTokenCount"`
	} `json:"usageMetadata"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

type geminiFileData struct {
	MimeType string `json:"mimeType"`
	FileURI  string `json:"fileUri"`
}

type geminiInlineData struct {
	MimeType string `json:"mimeType"`
	Data     string `json:"data"`
}

type geminiFunctionCall struct {
	ID   string         `json:"id"`
	Name string         `json:"name"`
	Args map[string]any `json:"args"`
}

type geminiFunctionResponse struct {
	Name     string            `json:"name"`
	ID       string            `json:"id"`
	Response map[string]string `json:"response"`
}

type geminiPartPayload struct {
	Text             string                  `json:"text,omitempty"`
	FileData         *geminiFileData         `json:"fileData,omitempty"`
	InlineData       *geminiInlineData       `json:"inlineData,omitempty"`
	FunctionCall     *geminiFunctionCall     `json:"functionCall,omitempty"`
	FunctionResponse *geminiFunctionResponse `json:"functionResponse,omitempty"`
	ThoughtSignature string                  `json:"thoughtSignature,omitempty"`
}

type geminiContent struct {
	Role  string              `json:"role,omitempty"`
	Parts []geminiPartPayload `json:"parts"`
}

type geminiFunctionDecl struct {
	Name                 string `json:"name"`
	Description          string `json:"description"`
	ParametersJsonSchema any    `json:"parametersJsonSchema"`
}

type geminiTools struct {
	FunctionDeclarations []geminiFunctionDecl `json:"functionDeclarations"`
}

type geminiThinkingConfig struct {
	ThinkingBudget  int  `json:"thinkingBudget"`
	IncludeThoughts bool `json:"includeThoughts"`
}

type geminiGenerationConfig struct {
	MaxOutputTokens int                   `json:"maxOutputTokens"`
	ThinkingConfig  *geminiThinkingConfig `json:"thinkingConfig,omitempty"`
}

type geminiRequest struct {
	Contents          []geminiContent        `json:"contents"`
	SystemInstruction geminiContent          `json:"systemInstruction"`
	GenerationConfig  geminiGenerationConfig `json:"generationConfig"`
	Tools             []geminiTools          `json:"tools,omitempty"`
}

func (geminiProtocol) buildRequest(p *OpenAICompatibleProvider, in nativeRequestInput) (string, any, error) {
	var turns []geminiContent
	var pendingToolImages []geminiPartPayload
	flushToolImages := func() {
		if len(pendingToolImages) == 0 {
			return
		}
		// Keep the complete function-response batch ahead of image input.
		// Ordinary user image parts also work with pre-Gemini-3 models.
		parts := append([]geminiPartPayload{{Text: "Attached image(s) from tool result:"}}, pendingToolImages...)
		if len(turns) > 0 && turns[len(turns)-1].Role == "user" {
			turns[len(turns)-1].Parts = append(turns[len(turns)-1].Parts, parts...)
		} else {
			turns = append(turns, geminiContent{Role: "user", Parts: parts})
		}
		pendingToolImages = nil
	}

	for _, msg := range in.history {
		if msg.Role != "tool" {
			flushToolImages()
		}
		role := "user"
		if msg.Role == "assistant" {
			role = "model"
		}
		var parts []geminiPartPayload
		if msg.Role == "tool" {
			parts = append(parts, geminiPartPayload{FunctionResponse: &geminiFunctionResponse{Name: msg.Name, ID: msg.ToolCallID, Response: map[string]string{"result": msg.Content}}})
			pendingToolImages = append(pendingToolImages, generateContentBlockParts(msg.ContentBlocks)...)
		} else {
			if msg.Content != "" {
				parts = append(parts, geminiPartPayload{Text: msg.Content})
			}
			parts = append(parts, generateContentBlockParts(msg.ContentBlocks)...)
			for callIdx, call := range msg.ToolCalls {
				var arguments map[string]any
				if err := json.Unmarshal([]byte(call.Function.Arguments), &arguments); err != nil || arguments == nil {
					arguments = map[string]any{"_raw_arguments": call.Function.Arguments}
				}
				part := geminiPartPayload{FunctionCall: &geminiFunctionCall{ID: call.ID, Name: call.Function.Name, Args: arguments}}
				if msg.Provider == p.Config.ActiveProvider && msg.Model == p.Config.Model {
					exactSig := ""
					fallbackSig := ""
					for _, block := range msg.ContentBlocks {
						if block.Type != "signature" || block.Signature == "" {
							continue
						}
						if block.ToolCallID == call.ID {
							exactSig = block.Signature
						} else if block.ToolCallID == "" && fallbackSig == "" {
							fallbackSig = block.Signature
						}
					}
					if exactSig != "" {
						part.ThoughtSignature = exactSig
					} else if callIdx == 0 && fallbackSig != "" {
						part.ThoughtSignature = fallbackSig
					}
				}
				parts = append(parts, part)
			}
		}
		if len(parts) > 0 {
			if len(turns) > 0 && turns[len(turns)-1].Role == role {
				turns[len(turns)-1].Parts = append(turns[len(turns)-1].Parts, parts...)
			} else {
				turns = append(turns, geminiContent{Role: role, Parts: parts})
			}
		}
	}
	flushToolImages()
	if len(turns) > 0 && turns[0].Role != "user" {
		turns = append([]geminiContent{{
			Role:  "user",
			Parts: []geminiPartPayload{{Text: message.OmittedContextPlaceholder}},
		}}, turns...)
	}

	definitions := make([]geminiFunctionDecl, 0, len(in.tools))
	for _, definition := range in.tools {
		fn := definition.Function
		definitions = append(definitions, geminiFunctionDecl{
			Name:                 fn.Name,
			Description:          fn.Description,
			ParametersJsonSchema: fn.Parameters,
		})
	}

	generation := geminiGenerationConfig{MaxOutputTokens: in.maxTokens}
	if effort := normalizedReasoningEffort(p.Config); effort == "" || effort == "off" || effort == "none" {
		if in.hasReasoningCap {
			if in.canDisableReasoning {
				generation.ThinkingConfig = &geminiThinkingConfig{ThinkingBudget: 0, IncludeThoughts: false}
			} else {
				return "", nil, fmt.Errorf("reasoning:off is not supported by Gemini model %q; select a model that supports disabling thinking", in.modelName)
			}
		}
	} else {
		generation.ThinkingConfig = &geminiThinkingConfig{ThinkingBudget: p.GetLimits().ReasoningTokenBudgets[effort], IncludeThoughts: true}
	}

	payload := geminiRequest{
		Contents:          turns,
		SystemInstruction: geminiContent{Parts: []geminiPartPayload{{Text: strings.Join(in.system, "\n\n")}}},
		GenerationConfig:  generation,
	}
	if len(definitions) > 0 {
		payload.Tools = []geminiTools{{FunctionDeclarations: definitions}}
	}

	base := in.base
	if !strings.HasSuffix(base, "/v1beta") && !strings.HasSuffix(base, "/v1") {
		base += "/v1beta"
	}
	return base + "/models/" + url.PathEscape(strings.TrimPrefix(in.modelName, "models/")) + ":streamGenerateContent?alt=sse", payload, nil
}

func (geminiProtocol) handleEvent(s *nativeStreamState, data []byte) (bool, error) {
	var event geminiEvent
	if err := json.Unmarshal(data, &event); err != nil {
		return false, fmt.Errorf("invalid provider event: %w", err)
	}
	if event.Error != nil {
		return false, fmt.Errorf("provider error: %s", transport.RedactDiagnostic(event.Error.Message))
	}

	if event.UsageMetadata.Input > 0 {
		s.result.PromptTokens = max(s.result.PromptTokens, event.UsageMetadata.Input)
	}
	if out := event.UsageMetadata.Output + event.UsageMetadata.Thinking; out > 0 {
		s.result.CompletionTokens = max(s.result.CompletionTokens, out)
	}
	if event.UsageMetadata.Cached > 0 {
		s.result.CacheReadTokens = max(s.result.CacheReadTokens, event.UsageMetadata.Cached)
	}
	if len(event.Candidates) == 0 {
		return false, nil
	}
	candidate := event.Candidates[0]
	for _, part := range candidate.Content.Parts {
		if part.Text != "" {
			kind := "text"
			if part.Thinking {
				kind = "reasoning"
			}
			s.emit(kind, part.Text)
		}
		partCallID := ""
		if part.FunctionCall != nil {
			call := part.FunctionCall
			index := len(s.calls)
			rawArgs := strings.TrimSpace(string(call.Arguments))
			if rawArgs == "" || rawArgs == "null" {
				rawArgs = "{}"
			}
			s.setCall(index, nativeItem{ID: call.ID, Name: call.Name, Arguments: rawArgs})
			if added := s.calls[index]; added != nil {
				partCallID = added.ID
			}
		}
		if part.Signature != "" {
			if len(s.result.ContentBlocks) >= maxResponseToolCalls {
				return false, fmt.Errorf("excessive provider content blocks")
			}
			if err := s.budget.add(part.Signature); err != nil {
				return false, err
			}
			s.result.ContentBlocks = append(s.result.ContentBlocks, message.ContentBlock{Type: "signature", Signature: part.Signature, ToolCallID: partCallID})
		}
	}
	if candidate.FinishReason != "" {
		s.finish = candidate.FinishReason
		s.complete = true
	}
	return false, nil
}
