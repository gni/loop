package agent

import (
	"errors"
	"fmt"

	"github.com/gni/loop/pkg/db"
)

// AppendInteractiveMessage records foreground input outside the model loop.
// Returns only errors from this save so a stale failure from an earlier
// cancelled turn is not misreported when the current command actually saved.
func (a *Agent) AppendInteractiveMessage(messages *[]db.Message, id string, msg db.Message) error {
	appendHistoryMessage(a, messages, id, msg)
	var opErr error
	checkpointOK := false
	if !a.Ephemeral && id != "" {
		if err := a.CheckpointSession(a.Context(), id, *messages); err != nil {
			err = fmt.Errorf("save interactive history: %w", err)
			a.recordPersistenceError(err)
			opErr = errors.Join(opErr, err)
		} else {
			checkpointOK = true
		}
	}
	syncOK := a.SyncSessionState == nil
	if a.SyncSessionState != nil {
		if err := a.SyncSessionState(*messages, a.ToolSelection, id, false); err != nil {
			err = fmt.Errorf("sync interactive history: %w", err)
			a.recordPersistenceError(err)
			opErr = errors.Join(opErr, err)
		} else {
			syncOK = true
		}
	}
	if checkpointOK && syncOK {
		a.clearPersistenceError()
	}
	return opErr
}
