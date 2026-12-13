package agent

import (
	"errors"
	"testing"
)

func TestGuardRecognizesEquivalentCallsAndAllowsPolling(t *testing.T) {
	g := NewTurnExecutionGuardWithConfig(2, nil)
	const command = `{"command":"echo ok","dir":"."}`
	for range 2 {
		g.RecordPostExecution("bash", command, "ok", nil)
	}
	var repetition *RepetitionError
	err := g.CheckPreExecution("bash", `{"dir":".", "command":"echo ok"}`)
	if !errors.As(err, &repetition) {
		t.Fatalf("expected a repeated call, got %v", err)
	}
	if err := g.CheckPreExecution("bash", `{"command":"echo different"}`); err != nil {
		t.Fatal(err)
	}
	const status = `{"task_id":"task-1"}`
	for range 2 {
		g.RecordPostExecution("get_task_status", status, "running", nil)
	}
	if err := g.CheckPreExecution("get_task_status", status); err != nil {
		t.Fatal(err)
	}
}
