package agent

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/gni/loop/pkg/db"
)

// Model a coding session with repeated reads, edits and test runs. Keep the
// transcript fixed so changes to request preparation are directly comparable.
func codingHistory(steps int) []db.Message {
	history := []db.Message{
		{Role: "system", Content: "You are a coding agent."},
		{Role: "user", Content: "Fix the parser and run the tests."},
	}
	for i := range steps {
		id := fmt.Sprintf("call-%d", i)
		path := fmt.Sprintf("pkg/parser/file%d.go", i%11)
		name, args := "read", fmt.Sprintf(`{"path":%q}`, path)
		output := strings.Repeat("if len(input) < limit { return parseToken(input) }\n", 78)
		switch i % 4 {
		case 2:
			name, args, output = "edit", fmt.Sprintf(`{"path":%q,"oldText":"n < 1","newText":"n <= 1"}`, path), "edit applied"
		case 3:
			name, args, output = "bash", `{"command":"go test ./pkg/parser"}`, "ok   project/pkg/parser"
		}
		call := db.ToolCall{ID: id, Type: "function", Function: db.ToolFunction{Name: name, Arguments: args}}
		history = append(history,
			db.Message{Role: "assistant", ToolCalls: []db.ToolCall{call}},
			db.Message{Role: "tool", Name: name, ToolCallID: id, Content: output})
	}
	return history
}

func BenchmarkCodingHistory(b *testing.B) {
	a := testAgent(b)
	history := codingHistory(64)
	b.Run("Usage", func(b *testing.B) {
		for b.Loop() {
			a.GetGlobalTokenUsage(history, nil)
		}
	})
	for _, limit := range []int{8192, 131072} {
		b.Run(fmt.Sprintf("Request%dK", limit/1024), func(b *testing.B) {
			cfg := *a.Config
			cfg.ContextWindowLimit, cfg.AutoAdaptContext = limit, false
			p := &OpenAICompatibleProvider{Config: &cfg}
			// Exercise the offline estimator without network requests.
			p.requestCounter().retryAfter = time.Now().Add(time.Hour)
			ctx := b.Context()
			for b.Loop() {
				_, _, err := p.prepareChatCompletionRequestContext(ctx, inferenceMessages(ctx, history), a.inferenceTools(ctx, nil))
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
