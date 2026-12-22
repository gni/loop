package agent

import (
	"context"
	"testing"

	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/db"
)

func TestAppendInteractiveMessageClearsStalePersistenceError(t *testing.T) {
	store, err := db.NewJSONLStore(t.TempDir())
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	a := NewAgentAt(config.DefaultConfig(), "", nil, t.TempDir())
	t.Cleanup(a.CancelLifetime)
	a.Store = store

	// Simulate two prior persistence failures left over from a cancelled turn.
	a.recordPersistenceError(context.Canceled)
	a.recordPersistenceError(context.Canceled)
	if a.PersistenceError() == nil {
		t.Fatal("expected stale persistence error to be recorded")
	}

	var msgs []db.Message
	msg := db.Message{Role: "user", ContextKind: "shell", Content: "[user manually executed local shell command: `pwd`]\n/workspace/tests"}
	if err := a.AppendInteractiveMessage(&msgs, "sess-1", msg); err != nil {
		t.Fatalf("expected successful save to return nil, got %v", err)
	}
	if err := a.PersistenceError(); err != nil {
		t.Fatalf("expected successful checkpoint to clear stale persistence error, got %v", err)
	}

	loaded, err := store.LoadMessages("sess-1")
	if err != nil {
		t.Fatalf("load messages: %v", err)
	}
	if len(loaded) != 1 || loaded[0].Content != msg.Content {
		t.Fatalf("unexpected persisted messages: %+v", loaded)
	}
}
