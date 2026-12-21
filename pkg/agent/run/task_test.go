package run

import (
	"testing"

	"github.com/gni/loop/pkg/domain/evidence"
	"github.com/gni/loop/pkg/domain/message"
	"github.com/gni/loop/pkg/domain/task"
)

func TestFailedCheckRequiresCorrection(t *testing.T) {
	ctx := WithTask(t.Context(), "task", "fix the failing test")
	changed := true
	ObserveTool(ctx, message.ToolCall{}, &evidence.Record{Kind: "file", Changed: &changed, MutationAt: 1}, false, false, nil)
	check := evidence.Check{Kind: "test", Command: "go test ./...", Status: evidence.Failed, StartedAt: 2}
	ObserveTool(ctx, message.ToolCall{}, &evidence.Record{Kind: "command", Checks: []evidence.Check{check}}, true, false, nil)
	reply := &message.Message{}
	if reminder := assessCompletion(ctx, reply, true); reminder == "" {
		t.Fatal("missing reminder about failed test")
	}
	if reminder := assessCompletion(ctx, reply, true); reminder != "" || reply.TaskState.Status != task.Unverified {
		t.Fatalf("expected a single reminder and unverified status, got %q, %s", reminder, reply.TaskState.Status)
	}
	check.Status, check.StartedAt = evidence.Passed, 3
	ObserveTool(ctx, message.ToolCall{}, &evidence.Record{Kind: "command", Checks: []evidence.Check{check}}, false, false, nil)
	if reminder := assessCompletion(ctx, reply, true); reminder != "" || reply.TaskState.Status != task.Completed {
		t.Fatalf("expected completed status after passing check, got %q, %s", reminder, reply.TaskState.Status)
	}
}

func TestShellCommandExpiresPriorVerification(t *testing.T) {
	ctx := WithTask(t.Context(), "task", "check the project")
	check := evidence.Check{Kind: "test", Status: evidence.Passed, StartedAt: 1}
	ObserveTool(ctx, message.ToolCall{}, &evidence.Record{Kind: "command", Checks: []evidence.Check{check}}, false, false, nil)
	observation := &evidence.Record{Kind: "command", Outcome: evidence.Succeeded}
	ObserveTool(ctx, message.ToolCall{}, observation, false, true, nil)
	if TaskSnapshot(ctx).Verification.Stage != "verified" {
		t.Fatal("read-only command invalidated successful test")
	}
	ObserveTool(ctx, message.ToolCall{}, observation, false, false, nil)
	if v := TaskSnapshot(ctx).Verification; v.Stage == "verified" || v.Changed {
		t.Fatalf("unclassified shell command yielded incorrect evidence: %+v", v)
	}
}
