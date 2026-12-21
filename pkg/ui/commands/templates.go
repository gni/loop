package commands

import (
	"strings"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/resources"
	"github.com/gni/loop/pkg/ui/slash"
)

// ExpandPromptTemplate runs before local dispatch. Never turn a built-in or
// a pasted shortcut into a message to the model.
func ExpandPromptTemplate(a *agent.Agent, cmdName, args string) (string, bool) {
	if !strings.HasPrefix(cmdName, "/") || slash.Builtin(strings.ToLower(cmdName)) != "" {
		return "", false
	}
	expanded, ok := resources.ExpandTemplate(cmdName[1:], args, a.PromptDirectories())
	return strings.TrimSpace(expanded), ok
}
