package agent

import (
	"context"
	"errors"
	"io"
	"testing"

	"loop/pkg/db"
	"loop/pkg/ui/style"
)

type singleReplyProvider struct{}

func (singleReplyProvider) CheckThinkingSupport(context.Context) bool { return false }
func (singleReplyProvider) StreamChatCompletions(context.Context, []db.Message, []Tool, chan<- StreamChunk) (*db.Message, error) {
	return &db.Message{Role: "assistant", Content: "Done."}, nil
}

func TestAgentEndFailureUsesOperationContext(t *testing.T) {
	for _, want := range []RunStatus{RunFailed, RunCancelled} {
		t.Run(string(want), func(t *testing.T) {
			a := testAgent(t)
			a.LLMProvider = singleReplyProvider{}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			a.EventSink = func(event Event) error {
				if event.Type == "agent_end" {
					if want == RunCancelled {
						cancel()
					}
					return context.DeadlineExceeded
				}
				return nil
			}
			var history []db.Message
			result, err := a.RunAgentLoop(ctx, io.Discard, &history, "Say done", nil, style.GetTheme("plain"), true, "")
			if !errors.Is(err, context.DeadlineExceeded) || result.Status != want || result.Text != "Done." {
				t.Fatalf("got status %q, text %q, error %v", result.Status, result.Text, err)
			}
		})
	}
}
