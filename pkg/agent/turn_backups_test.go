package agent

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTurnBackupsSwitchHistoryAndFork(t *testing.T) {
	a := testAgent(t)
	existing := filepath.Join(a.WorkspaceRoot, "a.txt")
	newFile := filepath.Join(a.WorkspaceRoot, "b.txt")
	if err := os.WriteFile(existing, []byte("v0\n"), 0644); err != nil {
		t.Fatal(err)
	}
	read, _ := a.Registry.Lookup("read")
	write, _ := a.Registry.Lookup("write")
	edit, _ := a.Registry.Lookup("edit")

	// Turn 1: two edits to a.txt + create b.txt.
	turn1 := a.TurnBackups.BeginTurn("update a and create b")
	if _, err := read.Execute(a, `{"path":"a.txt"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := edit.Execute(a, `{"path":"a.txt","updates":[{"oldText":"v0","newText":"v1"}]}`); err != nil {
		t.Fatal(err)
	}
	if _, err := edit.Execute(a, `{"path":"a.txt","updates":[{"oldText":"v1","newText":"v2"}]}`); err != nil {
		t.Fatal(err)
	}
	if _, err := write.Execute(a, `{"path":"b.txt","content":"created\n"}`); err != nil {
		t.Fatal(err)
	}
	a.TurnBackups.EndTurn(turn1)

	// Turn 2: read-only, must not create a backup entry.
	turn2 := a.TurnBackups.BeginTurn("just ask a question")
	a.TurnBackups.EndTurn(turn2)

	// Turn 3: edit a.txt v2 -> v3 and b.txt created -> updated.
	turn3 := a.TurnBackups.BeginTurn("polish a and b")
	if _, err := edit.Execute(a, `{"path":"a.txt","updates":[{"oldText":"v2","newText":"v3"}]}`); err != nil {
		t.Fatal(err)
	}
	if _, err := edit.Execute(a, `{"path":"b.txt","updates":[{"oldText":"created","newText":"updated"}]}`); err != nil {
		t.Fatal(err)
	}
	a.TurnBackups.EndTurn(turn3)

	tl := a.TurnBackupTimeline()
	if len(tl.Entries) != 2 || tl.HeadID != 3 || tl.Entries[0].ID != 1 || tl.Entries[1].ID != 3 {
		t.Fatalf("unexpected timeline: %+v", tl)
	}

	// Step back to #1.
	res := a.RollbackTurnBackups(1, false)
	if res.FromID != 3 || res.ToID != 1 || len(res.Conflicts) != 0 {
		t.Fatalf("unexpected rollback to #1: %+v", res)
	}
	if got, _ := os.ReadFile(existing); string(got) != "v2\n" {
		t.Fatalf("expected a.txt at v2, got %q", got)
	}
	if got, _ := os.ReadFile(newFile); string(got) != "created\n" {
		t.Fatalf("expected b.txt at created, got %q", got)
	}

	// Jump all the way back to #0 (initial state).
	res = a.SwitchTurnBackup(0, false)
	if res.FromID != 1 || res.ToID != 0 || len(res.Conflicts) != 0 {
		t.Fatalf("unexpected switch to #0: %+v", res)
	}
	if got, _ := os.ReadFile(existing); string(got) != "v0\n" {
		t.Fatalf("expected a.txt at v0, got %q", got)
	}
	if _, err := os.Stat(newFile); !os.IsNotExist(err) {
		t.Fatalf("expected b.txt deleted at #0, err=%v", err)
	}

	// Jump forward to latest (#3).
	res = a.SwitchTurnBackupLatest(false)
	if res.FromID != 0 || res.ToID != 3 || len(res.Conflicts) != 0 {
		t.Fatalf("unexpected switch to latest: %+v", res)
	}
	if got, _ := os.ReadFile(existing); string(got) != "v3\n" {
		t.Fatalf("expected a.txt at v3, got %q", got)
	}
	if got, _ := os.ReadFile(newFile); string(got) != "updated\n" {
		t.Fatalf("expected b.txt at updated, got %q", got)
	}

	// Step back to #1, then make a new turn (#4) -> drops redo tail (#3).
	a.SwitchTurnBackup(1, false)
	turn4 := a.TurnBackups.BeginTurn("alternate branch")
	if _, err := read.Execute(a, `{"path":"a.txt"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := edit.Execute(a, `{"path":"a.txt","updates":[{"oldText":"v2","newText":"v2-alt"}]}`); err != nil {
		t.Fatal(err)
	}
	a.TurnBackups.EndTurn(turn4)

	tl = a.TurnBackupTimeline()
	if len(tl.Entries) != 2 || tl.HeadID != 4 || tl.Entries[0].ID != 1 || tl.Entries[1].ID != 4 {
		t.Fatalf("expected redo tail replaced by #4, got %+v", tl)
	}
	if res := a.SwitchTurnBackup(3, false); !res.NotFound {
		t.Fatalf("expected dropped #3 to be NotFound, got %+v", res)
	}
}

func TestTurnBackupsConflictKeepsHeadAndForceSwitches(t *testing.T) {
	a := testAgent(t)
	fileA := filepath.Join(a.WorkspaceRoot, "doc.txt")
	fileB := filepath.Join(a.WorkspaceRoot, "other.txt")
	if err := os.WriteFile(fileA, []byte("A\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileB, []byte("one\n"), 0644); err != nil {
		t.Fatal(err)
	}
	read, _ := a.Registry.Lookup("read")
	edit, _ := a.Registry.Lookup("edit")

	t1 := a.TurnBackups.BeginTurn("edit both")
	if _, err := read.Execute(a, `{"path":"doc.txt"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := read.Execute(a, `{"path":"other.txt"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := edit.Execute(a, `{"path":"doc.txt","updates":[{"oldText":"A","newText":"B"}]}`); err != nil {
		t.Fatal(err)
	}
	if _, err := edit.Execute(a, `{"path":"other.txt","updates":[{"oldText":"one","newText":"two"}]}`); err != nil {
		t.Fatal(err)
	}
	a.TurnBackups.EndTurn(t1)

	// External edit to doc.txt must block switching BOTH files and keep HEAD at #1.
	if err := os.WriteFile(fileA, []byte("manual\n"), 0644); err != nil {
		t.Fatal(err)
	}
	res := a.SwitchTurnBackup(0, false)
	if len(res.Conflicts) != 1 || len(res.Restored) != 0 {
		t.Fatalf("expected atomic conflict with 0 restored, got %+v", res)
	}
	if got, _ := os.ReadFile(fileB); string(got) != "two\n" {
		t.Fatalf("expected other.txt untouched on conflict, got %q", got)
	}
	if a.TurnBackupTimeline().HeadID != 1 {
		t.Fatalf("expected HEAD still at #1, got %d", a.TurnBackupTimeline().HeadID)
	}

	// Forced switch restores both cleanly and moves HEAD to #0.
	resForce := a.SwitchTurnBackup(0, true)
	if len(resForce.Conflicts) != 0 || len(resForce.Restored) != 2 || resForce.ToID != 0 {
		t.Fatalf("expected forced restore success, got %+v", resForce)
	}
	if got, _ := os.ReadFile(fileA); string(got) != "A\n" {
		t.Fatalf("expected A restored, got %q", got)
	}
	if got, _ := os.ReadFile(fileB); string(got) != "one\n" {
		t.Fatalf("expected one restored, got %q", got)
	}

	// Redo brings both forward again.
	resRedo := a.RedoTurnBackups(1, false)
	if len(resRedo.Conflicts) != 0 || resRedo.ToID != 1 {
		t.Fatalf("expected redo to #1, got %+v", resRedo)
	}
	if got, _ := os.ReadFile(fileA); string(got) != "B\n" {
		t.Fatalf("expected B restored by redo, got %q", got)
	}
}

func TestTurnBackupsUncommittedWriteDoesNotCorruptOrDelete(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "keep.txt")
	if err := os.WriteFile(path, []byte("v0"), 0644); err != nil {
		t.Fatal(err)
	}
	store := NewTurnBackupStore()

	// Turn 1 commits v0 -> v1.
	t1 := store.BeginTurn("commit v1")
	store.RecordPreMutation(path, dir)
	if err := os.WriteFile(path, []byte("v1"), 0644); err != nil {
		t.Fatal(err)
	}
	store.RecordPostMutation(path, []byte("v1"))
	store.EndTurn(t1)

	// Turn 2 records pre-mutation then fails before commit (no RecordPostMutation).
	t2 := store.BeginTurn("failed write")
	store.RecordPreMutation(path, dir)
	store.EndTurn(t2)

	if store.Count() != 1 {
		t.Fatalf("expected failed uncommitted turn not recorded, got %d turns", store.Count())
	}

	// Rollback to #0 and redo back to #1 must never conflict or delete keep.txt.
	resBack := store.SwitchToID(0, false, nil)
	if len(resBack.Conflicts) != 0 || len(resBack.Deleted) != 0 {
		t.Fatalf("unexpected rollback result: %+v", resBack)
	}
	if got, _ := os.ReadFile(path); string(got) != "v0" {
		t.Fatalf("expected v0, got %q", got)
	}

	resRedo := store.SwitchToID(1, false, nil)
	if len(resRedo.Conflicts) != 0 || len(resRedo.Deleted) != 0 {
		t.Fatalf("unexpected redo result: %+v", resRedo)
	}
	if got, _ := os.ReadFile(path); string(got) != "v1" {
		t.Fatalf("expected v1 preserved on redo, got %q", got)
	}

	// Also verify uncommitted pre-mutation from an earlier HEAD does not drop redo tail.
	store.SwitchToID(0, false, nil)
	t3 := store.BeginTurn("failed from #0")
	store.RecordPreMutation(path, dir)
	store.EndTurn(t3)
	if store.Count() != 1 {
		t.Fatalf("expected redo tail preserved after failed turn, got %d turns", store.Count())
	}
}

func TestTurnBackupsLimitsAndClearReset(t *testing.T) {
	dir := t.TempDir()
	store := NewTurnBackupStore()
	store.perFileLimit = 8
	store.totalLimit = 10
	store.maxTurns = 2

	big := filepath.Join(dir, "big.bin")
	if err := os.WriteFile(big, []byte("0123456789abcdef"), 0600); err != nil {
		t.Fatal(err)
	}
	t1 := store.BeginTurn("oversize")
	store.RecordPreMutation(big, dir)
	store.RecordPostMutation(big, []byte("0123456789abcdef"))
	store.EndTurn(t1)
	tl := store.Timeline()
	if len(tl.Entries) != 1 || len(tl.Entries[0].Skipped) != 1 {
		t.Fatalf("expected oversize file recorded as skipped, got %+v", tl)
	}

	// Clear must reset numbering back to #1.
	store.Clear()
	for i := 0; i < 3; i++ {
		p := filepath.Join(dir, string(rune('a'+i))+".txt")
		if err := os.WriteFile(p, []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
		tid := store.BeginTurn("turn")
		store.RecordPreMutation(p, dir)
		if err := os.WriteFile(p, []byte("y"), 0600); err != nil {
			t.Fatal(err)
		}
		store.RecordPostMutation(p, []byte("y"))
		store.EndTurn(tid)
	}
	tl = store.Timeline()
	if len(tl.Entries) != 2 || tl.HeadIndex != 2 || tl.HeadID != 3 || tl.Entries[0].ID != 2 {
		t.Fatalf("expected maxTurns=2 cap with reset IDs 2..3, got %+v", tl)
	}
}
