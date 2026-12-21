package tool

import (
	"encoding/json"
	"fmt"
	"strings"

	domaintool "github.com/gni/loop/pkg/domain/tool"
)

type AskUserOption = domaintool.AskUserOption
type UserInquirer = domaintool.UserInquirer

type AskUserTool struct {
	CustomHandler func(question string, options []AskUserOption, recommended string) (string, error)
}

func NewAskUserTool() *AskUserTool {
	return &AskUserTool{}
}

func (t *AskUserTool) Name() string { return "ask_user" }

func (t *AskUserTool) Definition() Tool {
	return Tool{
		Type: "function",
		Function: FunctionDefinition{
			Name:        "ask_user",
			Description: "Ask the user a structured question for clarification, disambiguation, or confirmation.",
			Parameters: JSONSchema{
				Type: "object",
				Properties: map[string]SchemaProp{
					"question": {
						Type:        "string",
						Description: "The question or clarification request to present to the user.",
					},
					"options": {
						Type:        "array",
						Description: "List of option labels for the user to select from. Do not add '(Recommended)' or 'Other'; the UI adds both.",
						Items:       &SchemaProp{Type: "string"},
					},
					"recommended": {
						Type:        "string",
						Description: "Exact option label to recommend.",
					},
				},
				Required: []string{"question"},
			},
		},
	}
}

func parseAskUserOptions(raw json.RawMessage) ([]AskUserOption, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var strOptions []string
	if err := json.Unmarshal(raw, &strOptions); err == nil {
		parsed := make([]AskUserOption, 0, len(strOptions))
		for _, s := range strOptions {
			parsed = append(parsed, AskUserOption{Label: s})
		}
		return parsed, nil
	}
	var objOptions []AskUserOption
	if err := json.Unmarshal(raw, &objOptions); err == nil {
		return objOptions, nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("invalid ask_user options: %w", err)
	}
	parsed := make([]AskUserOption, 0, len(items))
	for _, item := range items {
		var s string
		if err := json.Unmarshal(item, &s); err == nil {
			parsed = append(parsed, AskUserOption{Label: s})
			continue
		}
		var opt AskUserOption
		if err := json.Unmarshal(item, &opt); err != nil {
			return nil, fmt.Errorf("invalid ask_user options: %w", err)
		}
		parsed = append(parsed, opt)
	}
	return parsed, nil
}

type askUserArgs struct {
	Question    string          `json:"question"`
	Options     json.RawMessage `json:"options"`
	Recommended string          `json:"recommended"`
}

func (t *AskUserTool) funcTool() domaintool.FuncTool[askUserArgs] {
	return domaintool.FuncTool[askUserArgs]{
		Def:      t.Definition(),
		Fallback: func(in *askUserArgs, s string) { in.Question = s },
		Run: func(ctx AgentContext, raw askUserArgs) (string, error) {
			if strings.TrimSpace(raw.Question) == "" {
				return "", fmt.Errorf("question cannot be empty")
			}
			parsedOptions, err := parseAskUserOptions(raw.Options)
			if err != nil {
				return "", err
			}
			parsedOptions, resolvedRecommended := ResolveAskUserRecommendation(parsedOptions, raw.Recommended)
			if t.CustomHandler != nil {
				return t.CustomHandler(raw.Question, parsedOptions, resolvedRecommended)
			}
			if uq, ok := ctx.(UserInquirer); ok {
				return uq.AskUser(raw.Question, parsedOptions, resolvedRecommended)
			}
			return "", fmt.Errorf("no user input handler is available")
		},
	}
}

func (t *AskUserTool) Execute(ctx AgentContext, arguments string) (string, error) {
	return t.funcTool().Execute(ctx, arguments)
}
