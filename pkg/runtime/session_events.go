package runtime

import (
	"context"
	"time"

	"github.com/gni/loop/pkg/agent"
)

func (s *Session) event(event agent.Event) error {
	ctx := s.Agent.Context()
	if event.Type == "session_end" || event.Type == "agent_end" {
		ctx = context.WithoutCancel(ctx)
	}
	return s.eventContext(ctx, event)
}

func (s *Session) eventContext(ctx context.Context, event agent.Event) error {
	if event.Type == "tool_execution_end" && event.ToolCall != nil && event.ToolCall.Function.Name == "todo" && !event.IsError {
		if err := s.persistSettingsForContext(ctx, s.ID); err != nil {
			return err
		}
	}
	event.Version = 1
	if event.Time.IsZero() {
		event.Time = time.Now().UTC()
	}
	if event.SessionID == "" {
		event.SessionID = s.ID
	}
	if s.options.Events != nil {
		return s.options.Events(event)
	}
	return nil
}
