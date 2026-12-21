package runtime

import (
	"encoding/json"
	"fmt"
	"strings"

	todotool "github.com/gni/loop/pkg/agent/tool/todo"
	"github.com/gni/loop/pkg/domain/message"
	"github.com/gni/loop/pkg/domain/session"
	domaintool "github.com/gni/loop/pkg/domain/tool"
)

// restorePlan follows the selected branch, preserving snapshots through context
// compaction. Legacy sessions recover only acknowledged, successful todo calls;
// file edits, shell commands and other side effects are never replayed.
func restorePlan(entries []session.Record) ([]domaintool.TodoItem, error) {
	var plan []domaintool.TodoItem
	var matcher message.ToolResultMatcher
	hasCheckpoint, hasToolHistory := false, false
	replayMessage := func(msg message.Message) {
		match, matched := matcher.Next(msg)
		if msg.Role == "assistant" {
			for _, call := range msg.ToolCalls {
				if domaintool.NormalizeName(call.Function.Name) == "todo" {
					hasToolHistory = true
				}
			}
		}
		if !matched || domaintool.NormalizeName(match.Call.Function.Name) != "todo" {
			return
		}
		arguments := match.Call.Function.Arguments
		text := strings.ToLower(strings.TrimSpace(msg.Content))
		if msg.IsError || strings.HasPrefix(text, "system alert:") || strings.HasPrefix(text, "error:") {
			return
		}
		if updated, err := todotool.ReplayPlan(plan, arguments); err == nil {
			plan = updated
		}
	}
	for _, entry := range entries {
		switch entry.Type {
		case "settings":
			var saved map[string]json.RawMessage
			if err := json.Unmarshal(entry.Data, &saved); err != nil {
				return nil, fmt.Errorf("session settings: %w", err)
			}
			if raw, ok := saved["todos"]; ok {
				if err := json.Unmarshal(raw, &plan); err != nil {
					return nil, fmt.Errorf("session todo state: %w", err)
				}
				hasCheckpoint = true
				// A snapshot may precede the tool-result record that acknowledges it.
				// Those calls are already included and must not be applied twice.
				matcher.Reset()
			}
		case "", "message":
			replayMessage(entry.Message)
		case "context", "compaction":
			if !hasCheckpoint && !hasToolHistory {
				for _, msg := range entry.Messages {
					replayMessage(msg)
				}
			}
		}
	}
	return plan, nil
}
