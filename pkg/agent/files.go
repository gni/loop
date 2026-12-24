package agent

import (
	"context"
	"os"

	filetool "github.com/gni/loop/pkg/agent/tool/file"
)

func (a *Agent) ensureGuided() *GuidedController {
	if a == nil {
		return nil
	}
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	if a.Guided == nil {
		enabled := a.Config != nil && a.Config.GuidedMode
		a.Guided = NewGuidedController(enabled)
	}
	return a.Guided
}

func (a *Agent) IsGuidedMode() bool {
	if a == nil {
		return false
	}
	a.stateMu.Lock()
	guided := a.Guided
	a.stateMu.Unlock()
	if guided != nil {
		return guided.IsEnabled()
	}
	return a.LiveSettings().GuidedMode
}

func (a *Agent) SetGuidedMode(enabled bool) {
	_ = a.UpdateLiveSettings(func(next *LiveSettings) { next.GuidedMode = enabled })
}

func (a *Agent) BeginFileMutation(_ context.Context, path string, _ []byte, _ os.FileMode) (func(), error) {
	if a != nil && a.FileObservations != nil {
		if err := a.FileObservations.RecheckRevision(path); err != nil {
			return nil, err
		}
	}
	if a != nil && a.TurnBackups != nil {
		a.TurnBackups.RecordPreMutation(path, a.WorkspaceRoot)
	}
	return func() {}, nil
}

func (a *Agent) RecordRead(absPath string, data []byte) {
	if a != nil && a.FileObservations != nil {
		a.FileObservations.RecordRead(absPath, data)
	}
}

func (a *Agent) RecordReadRange(path string, data []byte, start, end int, complete bool) {
	if a != nil && a.FileObservations != nil {
		a.FileObservations.RecordReadRange(path, data, start, end, complete)
	}
}

func (a *Agent) InvalidateReadCoverage(path string) {
	if a != nil && a.FileObservations != nil {
		a.FileObservations.InvalidateCoverage(path)
	}
}

func (a *Agent) CheckMutationAllowed(absPath string, isEdit bool) error {
	if a == nil || a.FileObservations == nil {
		return nil
	}
	return a.FileObservations.CheckMutationAllowed(absPath, isEdit)
}

func (a *Agent) RecordMutation(absPath string, data []byte) {
	if a != nil && a.FileObservations != nil {
		a.FileObservations.RecordMutation(absPath, data)
	}
	if a != nil && a.TurnBackups != nil {
		a.TurnBackups.RecordPostMutation(absPath, data)
	}
}

func (a *Agent) TurnBackupCount() int {
	if a == nil || a.TurnBackups == nil {
		return 0
	}
	return a.TurnBackups.Count()
}

func (a *Agent) TurnBackupTimeline() TurnBackupTimeline {
	if a == nil || a.TurnBackups == nil {
		return TurnBackupTimeline{}
	}
	return a.TurnBackups.Timeline()
}

func (a *Agent) ClearTurnBackups() {
	if a != nil && a.TurnBackups != nil {
		a.TurnBackups.Clear()
	}
}

func (a *Agent) applyRollbackEffects(res RollbackResult) RollbackResult {
	reloaded := false
	for _, path := range append(append([]string(nil), res.RestoredPaths...), res.DeletedPaths...) {
		if a.FileObservations != nil {
			a.FileObservations.Forget(path)
		}
		if !reloaded && filetool.ShouldReloadSkillsForPath(a, path) {
			a.ReloadSkills()
			reloaded = true
		}
	}
	return res
}

func (a *Agent) RollbackTurnBackups(count int, force bool) RollbackResult {
	if a == nil || a.TurnBackups == nil {
		return RollbackResult{}
	}
	return a.applyRollbackEffects(a.TurnBackups.Rollback(count, force, a.SafePath))
}

func (a *Agent) RedoTurnBackups(count int, force bool) RollbackResult {
	if a == nil || a.TurnBackups == nil {
		return RollbackResult{}
	}
	return a.applyRollbackEffects(a.TurnBackups.StepForward(count, force, a.SafePath))
}

func (a *Agent) SwitchTurnBackup(id uint64, force bool) RollbackResult {
	if a == nil || a.TurnBackups == nil {
		return RollbackResult{NotFound: true}
	}
	return a.applyRollbackEffects(a.TurnBackups.SwitchToID(id, force, a.SafePath))
}

func (a *Agent) SwitchTurnBackupLatest(force bool) RollbackResult {
	if a == nil || a.TurnBackups == nil {
		return RollbackResult{}
	}
	return a.applyRollbackEffects(a.TurnBackups.SwitchToLatest(force, a.SafePath))
}
