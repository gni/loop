package message

import (
	"reflect"
	"testing"
)

func TestPairedHistoryPreservesCompleteBatches(t *testing.T) {
	history := []Message{
		{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "a"}, {ID: "b"}}},
		{Role: RoleTool, ToolCallID: "b", Content: "first"},
		{Role: RoleTool, ToolCallID: "a", Content: "second"},
		{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "a"}}},
		{Role: RoleTool, ToolCallID: "a", Content: "third"},
	}
	view := PairedToolHistory(history)
	if len(view) != len(history) || &view[0] != &history[0] {
		t.Fatal("complete history should be reused for inference")
	}
	recovered, changed := RecoverToolHistory(history)
	if changed || !reflect.DeepEqual(recovered, history) {
		t.Fatal("valid out-of-order results or reused call IDs triggered a repair")
	}
	recovered[1].Content = "changed"
	if history[1].Content != "first" {
		t.Fatal("session recovery shared its message slice with the source")
	}
}

func TestPairedHistoryRepairsOnlyBrokenResults(t *testing.T) {
	history := []Message{
		{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "a"}, {ID: "b"}}},
		{Role: RoleTool, ToolCallID: "a", Content: "original"},
		{Role: RoleTool, ToolCallID: "a", Content: "duplicate"},
		{Role: RoleUser, Content: "resume"},
		{Role: RoleTool, ToolCallID: "b", Content: "late"},
		{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "c"}}},
	}
	before := CloneAll(history)
	got, changed := RecoverToolHistory(history)
	if !changed || len(got) != len(history) || got[1].Content != "original" || got[3].Content != "resume" || got[4].Role != RoleAssistant {
		t.Fatalf("failed to detect a repair with no net change in length: %+v", got)
	}
	for i, id := range map[int]string{2: "b", 5: "c"} {
		if got[i].Role != RoleTool || got[i].ToolCallID != id || !got[i].IsError || got[i].ToolOutcome != "unknown" {
			t.Errorf("missing interruption for %q: %+v", id, got[i])
		}
	}
	if !reflect.DeepEqual(PairedToolHistory(history), got) || !reflect.DeepEqual(history, before) {
		t.Fatal("inference and recovery must agree without changing the saved history")
	}
	if _, changed := RecoverToolHistory(got); changed {
		t.Fatal("a second recovery should leave the history unchanged")
	}
	if empty, changed := RecoverToolHistory(history[4:5]); !changed || len(empty) != 0 {
		t.Fatal("an isolated orphan result should be removed")
	}
}
