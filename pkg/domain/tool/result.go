package tool

import (
	"encoding/json"

	"github.com/gni/loop/pkg/domain/evidence"
	"github.com/gni/loop/pkg/domain/message"
)

type ToolResult struct {
	Evidence   *evidence.Record       `json:"evidence,omitempty"`
	Output     string                 `json:"output"`
	Content    []message.ContentBlock `json:"content,omitempty"`
	Structured json.RawMessage        `json:"structured_content,omitempty"`
	IsError    bool                   `json:"is_error,omitempty"`
}

type ResultExecutor interface {
	ExecuteResult(AgentContext, string) (ToolResult, error)
}
