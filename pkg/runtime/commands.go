package runtime

import (
	"context"
	"fmt"
	"strings"

	"github.com/gni/loop/pkg/resources"
)

func (s *Session) Commands() []resources.Command {
	return s.Agent.ExtensionCommands()
}

func (s *Session) ExecuteCommand(ctx context.Context, name string, args []string) (string, error) {
	ctx, err := s.reserve(ctx)
	if err != nil {
		return "", err
	}
	defer s.releaseRun()
	if lifetime := s.Agent.Lifetime; lifetime != nil {
		s.mu.Lock()
		cancel := s.cancel
		s.mu.Unlock()
		stop := context.AfterFunc(lifetime, cancel)
		defer stop()
		if lifetime.Err() != nil {
			cancel()
		}
	}
	if !strings.HasPrefix(name, "/") {
		name = "/" + name
	}
	for _, command := range s.Commands() {
		if command.Name == name {
			return resources.RunCommand(ctx, command, args, s.Workspace, s.MessagesSnapshot(), s.Agent.ExtensionTimeout())
		}
	}
	return "", fmt.Errorf("extension command %q is not available", name)
}
