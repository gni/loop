package runtime

import (
	"errors"

	"github.com/gni/loop/pkg/agent"
)

func (s *Session) Reload() error {
	if err := s.lockIdle(); err != nil {
		return err
	}
	defer s.runMu.Unlock()
	cfg, err := s.Configuration()
	if err != nil {
		return err
	}
	applyErr := s.Agent.ReloadConfigResources(cfg)
	if !agent.ConfigApplied(applyErr) {
		return applyErr
	}
	s.Agent.SyncSessionSystemPrompt(&s.messages, s.storageID())
	return errors.Join(applyErr, s.Agent.PersistenceError())
}
