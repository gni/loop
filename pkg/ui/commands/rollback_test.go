package commands

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/config"
)

func TestHandleRollbackCommandTimelineAndSwitching(t *testing.T) {
	dir := t.TempDir()
	a := agent.NewAgentAt(config.DefaultConfig(), "", nil, dir)
	defer a.CancelLifetime()

	var buf bytes.Buffer
	handleRollbackCommand(a, []string{"/rollback", "list"}, &buf)
	if !strings.Contains(buf.String(), "no file backups") {
		t.Fatalf("unexpected empty list output: %q", buf.String())
	}

	buf.Reset()
	handleRollbackCommand(a, []string{"/rollback", "to", "#0"}, &buf)
	if !strings.Contains(buf.String(), "nothing to switch") {
		t.Fatalf("expected empty switch message, got %q", buf.String())
	}

	file := filepath.Join(dir, "x.txt")
	if err := os.WriteFile(file, []byte("v0"), 0644); err != nil {
		t.Fatal(err)
	}
	t1 := a.TurnBackups.BeginTurn("edit x to v1")
	a.TurnBackups.RecordPreMutation(file, dir)
	if err := os.WriteFile(file, []byte("v1"), 0644); err != nil {
		t.Fatal(err)
	}
	a.TurnBackups.RecordPostMutation(file, []byte("v1"))
	a.TurnBackups.EndTurn(t1)

	t2 := a.TurnBackups.BeginTurn("edit x to v2")
	a.TurnBackups.RecordPreMutation(file, dir)
	if err := os.WriteFile(file, []byte("v2"), 0644); err != nil {
		t.Fatal(err)
	}
	a.TurnBackups.RecordPostMutation(file, []byte("v2"))
	a.TurnBackups.EndTurn(t2)

	buf.Reset()
	handleRollbackCommand(a, []string{"/rollback", "list"}, &buf)
	out := buf.String()
	if !strings.Contains(out, "#0  initial state") || !strings.Contains(out, "#2") || !strings.Contains(out, "<- HEAD") {
		t.Fatalf("unexpected timeline output: %q", out)
	}

	buf.Reset()
	handleRollbackCommand(a, []string{"/rollback", "status"}, &buf)
	if !strings.Contains(buf.String(), "HEAD at #2") {
		t.Fatalf("unexpected status output: %q", buf.String())
	}

	buf.Reset()
	handleRollbackCommand(a, []string{"/rollback", "to", "#0"}, &buf)
	if !strings.Contains(buf.String(), "HEAD moved #2 -> #0") {
		t.Fatalf("unexpected switch output: %q", buf.String())
	}
	if got, _ := os.ReadFile(file); string(got) != "v0" {
		t.Fatalf("expected x.txt at v0, got %q", got)
	}

	buf.Reset()
	handleRollbackCommand(a, []string{"/rollback", "redo"}, &buf)
	if !strings.Contains(buf.String(), "HEAD moved #0 -> #1") {
		t.Fatalf("unexpected redo output: %q", buf.String())
	}
	if got, _ := os.ReadFile(file); string(got) != "v1" {
		t.Fatalf("expected x.txt at v1, got %q", got)
	}

	buf.Reset()
	handleRollbackCommand(a, []string{"/rollback", "to", "latest"}, &buf)
	if !strings.Contains(buf.String(), "HEAD moved #1 -> #2") {
		t.Fatalf("unexpected latest output: %q", buf.String())
	}
	if got, _ := os.ReadFile(file); string(got) != "v2" {
		t.Fatalf("expected x.txt at v2, got %q", got)
	}

	buf.Reset()
	handleRollbackCommand(a, []string{"/rollback", "badarg"}, &buf)
	if !strings.Contains(buf.String(), "usage: /rollback") {
		t.Fatalf("expected usage error, got %q", buf.String())
	}
}
