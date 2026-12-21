package agent

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gni/loop/pkg/agent/run"
	"github.com/gni/loop/pkg/agent/tool"
	filetool "github.com/gni/loop/pkg/agent/tool/file"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/domain/message"
)

func TestRequestHistoryKeepsSourceAndCalibratesMergedTurns(t *testing.T) {
	a := testAgent(t)
	a.Config.PromptCacheBreakpoints = true
	p := &OpenAICompatibleProvider{Config: a.Config}
	p.requestCounter().retryAfter = time.Now().Add(time.Hour)
	ctx := run.WithObjective(t.Context(), "Fix the parser")
	run.AddInstruction(ctx, "Keep the API")
	history := []db.Message{
		{Role: "system", Content: "Instructions"},
		{Role: "user", Content: "Fix the parser"},
		{Role: "user", Content: "Keep the API"},
		{Role: "assistant", ToolCalls: []db.ToolCall{{
			ID: "a", Type: "function", Function: db.ToolFunction{Name: "READ_FILE", Arguments: `{"path":"parser.go"}`},
		}}},
		{Role: "tool", Name: "READ_FILE", ToolCallID: "a", Content: "Code", ContentBlocks: []message.ContentBlock{{Type: "text", Text: "More"}}},
	}
	before := message.CloneAll(history)
	tools := []tool.Tool{filetool.NewReadTool().Definition()}
	prepared := inferenceMessages(ctx, history)
	if !isPinnedInstruction(prepared[1]) || !isPinnedInstruction(prepared[2]) {
		t.Fatal("lost the task or a later user instruction")
	}
	wire, estimated, err := p.prepareChatCompletionRequestContext(ctx, prepared, tools)
	if err != nil {
		t.Fatal(err)
	}
	var request struct {
		Messages []db.Message `json:"messages"`
	}
	if err := json.Unmarshal(wire, &request); err != nil {
		t.Fatal(err)
	}
	got := request.Messages
	if len(got) != 4 || got[1].Content != "Fix the parser\n\nKeep the API" || got[3].Content != "Code\nMore" {
		t.Fatalf("unexpected merged messages: %s", wire)
	}
	if len(got[2].ToolCalls) != 1 || got[2].ToolCalls[0].Function.Name != "read" || got[3].Name != "read" {
		t.Fatal("failed to normalize the tool name on both sides of the call")
	}
	if want := requestTokens(got) + EstimateToolSchemaTokens(prepareToolDefinitions(tools)); estimated != want {
		t.Errorf("calibration used %d tokens, want %d after merging", estimated, want)
	}
	a.GetGlobalTokenUsage(history, nil)
	if !reflect.DeepEqual(history, before) {
		t.Fatal("preparing the request or usage display changed saved history")
	}
}

func TestContextPrioritizesLatestUnambiguousFileResult(t *testing.T) {
	read := db.ToolCall{ID: "a", Function: db.ToolFunction{Name: "read_file", Arguments: `{"path":"x.go"}`}}
	command := db.ToolCall{ID: "b", Function: db.ToolFunction{Name: "bash", Arguments: `{"command":"go test"}`}}
	history := []db.Message{
		{Role: "assistant", ToolCalls: []db.ToolCall{read}},
		{Role: "tool", ToolCallID: "a", Content: "old"},
		{Role: "assistant", ToolCalls: []db.ToolCall{read, command}},
		{Role: "tool", ToolCallID: "b", Content: "ok"},
		{Role: "tool", ToolCallID: "a", Content: "latest"},
		{Role: "assistant", ToolCalls: []db.ToolCall{read, read}},
		{Role: "tool", ToolCallID: "a", Content: "ambiguous"},
		{Role: "assistant", Content: "done"},
		{Role: "user", Content: "continue"},
	}
	units := contextUnitsFor(history, false)
	if len(units) != 5 || units[0].priority != 1 || units[1].priority != 2 || units[2].priority != 1 {
		t.Fatalf("unexpected file priorities: %+v", units)
	}
}

func TestHistoricalErrorMarkersPreserveSourceCode(t *testing.T) {
	const tags = "</parameter></function></tool_call>"
	code := "const errorExample = " + tags
	if historicalToolFailed(db.Message{Content: code}) || sanitizeHistoricalToolError(code, false) != code {
		t.Fatal("source code containing a tool tag was treated as a failure")
	}
	for _, prefix := range []string{" \tErRoR: ", "ERROR [read] ", "[Error] "} {
		if got := sanitizeHistoricalToolError(prefix+tags, false); got != prefix+strings.Repeat("[malformed-tag]", 3) {
			t.Errorf("unexpected sanitized output %q", got)
		}
	}
}
