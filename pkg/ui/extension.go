package ui

import (
	"io"
	"path/filepath"
	"strings"

	"github.com/gni/loop/pkg/agent"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/domain/message"
	"github.com/gni/loop/pkg/domain/tool"
	"github.com/gni/loop/pkg/resources"
	"github.com/gni/loop/pkg/ui/slash"
)

type ExtensionInfo struct {
	Name     string
	Path     string
	Location string
}

func ListAgentExtensions(a *agent.Agent) []ExtensionInfo {
	return listAgentExtensions(a, resources.PromptTemplates(a.PromptDirectories()))
}

func listAgentExtensions(a *agent.Agent, templates map[string]tool.PromptTemplate) []ExtensionInfo {
	var extensions []ExtensionInfo
	for _, command := range a.ExtensionCommands() {
		name := strings.TrimPrefix(command.Name, "/")
		if _, shadowed := templates[name]; shadowed || slash.Builtin(command.Name) != "" || !tool.IsSafeIdentifier(name) {
			continue
		}
		location := "global"
		if relative, err := filepath.Rel(a.GetWorkspaceRoot(), command.Path); err == nil && filepath.IsLocal(relative) {
			location = "project"
		}
		extensions = append(extensions, ExtensionInfo{Name: command.Name, Path: command.Path, Location: location})
	}
	return extensions
}

func RunExtension(
	a *agent.Agent,
	cmdName string,
	args []string,
	messages *[]db.Message,
	w io.Writer,
) (bool, error) {
	name := strings.TrimPrefix(cmdName, "/")
	if !tool.IsSafeIdentifier(name) {
		return false, nil
	}

	targetCmd := "/" + strings.ToLower(name)
	for _, command := range a.ExtensionCommands() {
		if command.Name != targetCmd {
			continue
		}
		var history []db.Message
		if messages != nil {
			a.MessagesMu.RLock()
			history = message.CloneAll(*messages)
			a.MessagesMu.RUnlock()
		}
		output, err := resources.RunCommand(a.Context(), command, args, a.GetWorkspaceRoot(), history, a.ExtensionTimeout())
		if output != "" {
			if _, writeErr := io.WriteString(w, output); writeErr != nil {
				return true, writeErr
			}
		}
		return true, err
	}
	return false, nil
}
