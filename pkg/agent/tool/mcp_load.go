package tool

import (
	"fmt"
	"strings"

	domaintool "github.com/gni/loop/pkg/domain/tool"
)

type MCPLoader interface {
	LoadMCPServer(name string) (string, error)
	DeferredMCPServers() []string
}

type loadMCPArgs struct {
	Name       string `json:"name"`
	ServerName string `json:"server"`
}

func NewLoadMCPTool() ToolExecutor {
	return domaintool.FuncTool[loadMCPArgs]{
		Def: NewFunctionTool(
			"load_mcp",
			"Connect a deferred MCP server and register its tools. Omit name to list deferred servers.",
			map[string]SchemaProp{
				"name": StringProp("Configured MCP server name to connect (optional: empty lists deferred servers)."),
			},
			"name",
		),
		Fallback: func(a *loadMCPArgs, s string) { a.Name = s },
		Run: func(ctx AgentContext, args loadMCPArgs) (string, error) {
			loader, ok := ctx.(MCPLoader)
			if !ok {
				return "", fmt.Errorf("agent does not support on-demand MCP loading")
			}
			name := strings.TrimSpace(FirstNonEmpty(args.Name, args.ServerName))
			deferred := loader.DeferredMCPServers()
			if name == "" {
				if len(deferred) == 0 {
					return "no MCP servers are deferred: every configured server is connected", nil
				}
				return fmt.Sprintf("deferred MCP servers: %s", strings.Join(deferred, ", ")), nil
			}
			summary, err := loader.LoadMCPServer(name)
			if err != nil {
				return "", err
			}
			if summary == "" {
				return fmt.Sprintf("connected MCP server '%s'", name), nil
			}
			return summary, nil
		},
	}
}
