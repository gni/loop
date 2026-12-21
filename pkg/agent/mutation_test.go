package agent

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/gni/loop/pkg/domain/message"
)

func TestFailFastOnlyBatchesInspections(t *testing.T) {
	a := testAgent(t)
	engine := NewTurnEngine(a, EnginePolicy{})
	batch := func(name string) []message.ToolCall {
		return []message.ToolCall{
			{Function: message.ToolFunction{Name: name, Arguments: `{"path":"first","content":"one"}`}},
			{Function: message.ToolFunction{Name: name, Arguments: `{"path":"second","content":"two"}`}},
		}
	}
	if engine.parallelBatchEnd(batch("write"), 0) != 2 {
		t.Fatal("expected disjoint writes to run together by default")
	}
	a.Config.BatchFailFast = true
	if engine.parallelBatchEnd(batch("write"), 0) != 1 {
		t.Fatal("a later write could run before a failed prerequisite")
	}
	if engine.parallelBatchEnd(batch("read"), 0) != 2 {
		t.Fatal("expected parallel reads to remain available")
	}
}

func TestOverwriteRequiresAllPagesOfCurrentRevision(t *testing.T) {
	a := testAgent(t)
	path := filepath.Join(a.WorkspaceRoot, "example.txt")
	if err := os.WriteFile(path, []byte("first\nsecond\nthird\n"), 0600); err != nil {
		t.Fatal(err)
	}
	read, _ := a.Registry.Lookup("read")
	edit, _ := a.Registry.Lookup("edit")
	write, _ := a.Registry.Lookup("write")
	page := func(args string) {
		t.Helper()
		if _, err := read.Execute(a, args); err != nil {
			t.Fatal(err)
		}
	}
	const first = `{"path":"example.txt","limit":1}`
	const replace = `{"path":"example.txt","content":"replacement"}`
	page(first)
	if _, err := write.Execute(a, replace); err == nil {
		t.Fatal("whole-file write allowed after one page")
	}
	if _, err := edit.Execute(a, `{"path":"example.txt","updates":[{"oldText":"first","newText":"edited"}]}`); err != nil {
		t.Fatalf("targeted edit failed: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "edited\nsecond\nthird\n" {
		t.Fatalf("unexpected edited file %q, %v", data, err)
	}
	page(`{"path":"example.txt","offset":3,"limit":1}`)
	page(`{"path":"example.txt","offset":2,"limit":1}`)
	if _, err := write.Execute(a, replace); err == nil {
		t.Fatal("combined pages from different revisions")
	}
	page(first)
	if _, err := write.Execute(a, replace); err != nil {
		t.Fatalf("whole-file write after complete coverage: %v", err)
	}
}
