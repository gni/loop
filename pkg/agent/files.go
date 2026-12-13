package agent

import (
	"context"
	"os"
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
}
