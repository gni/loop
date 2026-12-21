package file

import (
	"github.com/gni/loop/pkg/domain/evidence"
	"github.com/gni/loop/pkg/domain/message"
	domaintool "github.com/gni/loop/pkg/domain/tool"
)

// Text and image reads share argument checks, path resolution, limits, locking
// and observation. Detect image data from its bytes rather than its extension.
func (t *readTool) ExecuteResult(ctx domaintool.AgentContext, arguments string) (domaintool.ToolResult, error) {
	var blocks []message.ContentBlock
	observed := &evidence.Record{Kind: "read", Outcome: evidence.Succeeded}
	output, err := t.executeRead(ctx, arguments, &blocks, observed)
	if err != nil {
		observed.Outcome = evidence.Failed
	}
	return domaintool.ToolResult{Output: output, Content: blocks, IsError: err != nil, Evidence: observed}, err
}
