package message

import "slices"

// EnforceToolPairingInvariance keeps exactly one response for each tool call in
// the immediately preceding assistant message. Missing responses are marked as
// interrupted before the next conversation message or the end of history.
func EnforceToolPairingInvariance(messages []Message) []Message {
	repaired, _ := RecoverToolHistory(messages)
	return repaired
}

// RecoverToolHistory returns a detached message slice for session recovery and
// reports whether the caller needs to persist any repairs.
func RecoverToolHistory(messages []Message) ([]Message, bool) {
	if repaired := repairToolHistory(messages); repaired != nil {
		return repaired, true
	}
	return slices.Clone(messages), false
}

// PairedToolHistory reuses the input when all calls have results. Callers must
// treat the returned history as read-only unless they own the input.
func PairedToolHistory(messages []Message) []Message {
	if repaired := repairToolHistory(messages); repaired != nil {
		return repaired
	}
	return messages
}

// repairToolHistory returns nil when no repair was needed. Even a repair that
// drops every message returns a non-nil slice.
func repairToolHistory(messages []Message) []Message {
	var result []Message
	var pending []ToolCall
	unanswered := make(map[string]struct{})
	copyPrefix := func(end int) {
		if result == nil {
			result = make([]Message, end, len(messages)+len(unanswered))
			copy(result, messages[:end])
		}
	}
	closePending := func(end int) {
		for _, call := range pending {
			if _, ok := unanswered[call.ID]; !ok {
				continue
			}
			copyPrefix(end)
			result = append(result, Message{
				Role: RoleTool, ToolCallID: call.ID, Name: call.Function.Name,
				Content:     "[tool result unavailable after interruption; execution may have changed files or started processes. Inspect current state before retrying this operation.]",
				ToolOutcome: "unknown",
				IsError:     true,
			})
			delete(unanswered, call.ID)
		}
		pending = nil
	}
	for i := range messages {
		msg := &messages[i]
		if msg.Role == RoleTool {
			if _, ok := unanswered[msg.ToolCallID]; !ok {
				copyPrefix(i)
				continue
			}
			delete(unanswered, msg.ToolCallID)
		} else {
			closePending(i)
			if msg.Role == RoleAssistant {
				pending = msg.ToolCalls
				for _, call := range pending {
					unanswered[call.ID] = struct{}{}
				}
			}
		}
		if result != nil {
			result = append(result, *msg)
		}
	}
	closePending(len(messages))
	return result
}
