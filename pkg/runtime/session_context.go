package runtime

import (
	"context"
	"slices"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/domain/message"
	domainsession "github.com/gni/loop/pkg/domain/session"
	domaintool "github.com/gni/loop/pkg/domain/tool"
)

func (s *Session) adoptInteractive(messages []db.Message, tools []string, id string) error {
	return s.adoptInteractiveContext(s.Agent.Context(), messages, tools, id)
}

func (s *Session) adoptInteractiveContext(ctx context.Context, messages []db.Message, tools []string, id string) error {
	if id != "" {
		if err := domainsession.ValidateID(id); err != nil {
			return err
		}
	}
	switching := id != "" && id != s.ID
	// Accepted foreground history still belongs to the current session during
	// cancellation. Switching resources requires a live operation context.
	if switching {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	var restoredName string
	if switching {
		if s.Agent.PersistenceError() != nil {
			if err := s.checkpointMessages(ctx); err != nil {
				return err
			}
		}
		if err := s.persistSettingsIfActiveContext(ctx); err != nil {
			return err
		}
		cfg, err := s.Configuration()
		if err != nil {
			return err
		}
		var todos []domaintool.TodoItem
		if s.Store != nil {
			var entries []domainsession.Record
			if s.Store.HasMessages(id) {
				entries, err = s.Store.EntriesContext(ctx, id)
				if err != nil {
					return err
				}
			}
			if tools == nil {
				tools = s.startupTools
			}
			todos, err = restoreSettingsFromEntries(entries, cfg, &tools, s.options.KeepSelection, s.options.KeepDisabledTools)
			if err != nil {
				return err
			}
			restoredName = sessionNameFromEntries(entries)
		}
		applyErr := s.Agent.ApplyConfig(cfg)
		if !agent.ConfigApplied(applyErr) {
			return applyErr
		}
		if applyErr != nil {
			s.Agent.SetPendingSystemEvent(applyErr.Error())
		}
		if err := s.Agent.SetTodos(todos); err != nil {
			return err
		}
	}
	clonedTools := slices.Clone(tools)
	s.mu.Lock()
	if id != "" {
		s.ID = id
	}
	s.Agent.SetActiveSessionID(s.ID)
	if switching {
		s.Agent.RestoreSessionName(s.ID, restoredName)
	}
	s.Agent.MessagesMu.Lock()
	s.messages = message.CloneAll(messages)
	s.Agent.MessagesMu.Unlock()
	s.options.Tools = clonedTools
	s.mu.Unlock()
	s.Agent.LLMProviderMu.Lock()
	s.Agent.ToolSelection = clonedTools
	s.Agent.LLMProviderMu.Unlock()
	return nil
}
