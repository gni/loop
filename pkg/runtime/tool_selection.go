package runtime

import (
	"fmt"

	"github.com/gni/loop/pkg/agent/tool"
)

func (s *Session) validateTools(names []string) error {
	for _, name := range names {
		if !tool.IsSafeIdentifier(name) {
			return fmt.Errorf("invalid tool name %q", name)
		}
		if _, exists := s.Agent.Registry.Lookup(name); exists {
			continue
		}
		if owner, found := s.Agent.MCPToolServer(name); found {
			s.Agent.LLMProviderMu.RLock()
			enabled := s.Agent.Config != nil && s.Agent.Config.MCPServers[owner].Enabled
			s.Agent.LLMProviderMu.RUnlock()
			if enabled {
				continue
			}
		}
		return fmt.Errorf("unknown tool %q", name)
	}
	return nil
}
