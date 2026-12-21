package agent

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/gni/loop/pkg/agent/run"
	"github.com/gni/loop/pkg/agent/tool"
	domaintool "github.com/gni/loop/pkg/domain/tool"
)

type toolSearchArgs struct {
	Query  string `json:"query"`
	Server string `json:"server"`
	Limit  int    `json:"limit"`
}

func (a *Agent) newToolSearch() tool.ToolExecutor {
	return domaintool.FuncTool[toolSearchArgs]{
		Def: tool.NewFunctionTool("search_tools", "Discover matching tools for the next step. Prefer exact names or short queries.", map[string]tool.SchemaProp{
			"query":  tool.StringProp("Search words in tool names and descriptions"),
			"server": tool.StringProp("Optional configured server name"),
			"limit":  tool.NumberProp("Default 5, maximum 20. Exact names return one tool by default."),
		}, "query"),
		Fallback: func(in *toolSearchArgs, s string) { in.Query = s },
		Run: func(ctx tool.AgentContext, args toolSearchArgs) (string, error) {
			return a.runToolSearch(ctx, args)
		},
	}
}

func (a *Agent) runToolSearch(ctx tool.AgentContext, args toolSearchArgs) (string, error) {
	query := strings.ToLower(strings.TrimSpace(args.Query))
	if query == "" {
		return "", fmt.Errorf("query must not be empty")
	}
	// Discovery must not launch an executable integration. Connecting to a
	// deferred server is an explicit load_mcp action subject to approval.
	deferred := a.DeferredMCPServers()
	if args.Server != "" && slices.Contains(deferred, args.Server) {
		return "", fmt.Errorf("MCP server %q is deferred; use load_mcp before searching its tools", args.Server)
	}

	type match struct {
		definition  tool.Tool
		exact       bool
		words       int
		nameMatches int
	}
	var matches []match
	words := strings.Fields(query)
	slices.Sort(words)
	words = slices.Compact(words)
	runCtx := ctx.Context()
	a.LLMProviderMu.RLock()
	selection := a.ToolSelection
	a.LLMProviderMu.RUnlock()
	allowlist := run.ToolSearchAllowlist(runCtx, selection)
	cfg := a.configForRun(runCtx)
	for _, executor := range a.Registry.GetSearchableExecutors(allowlist) {
		name := executor.Name()
		if name == "search_tools" || a.toolUnavailableInContext(cfg, name) {
			continue
		}
		if args.Server != "" {
			owner, ok := a.MCPToolServer(name)
			if !ok || owner != args.Server {
				continue
			}
		}

		lowerName := strings.ToLower(name)
		entry := match{definition: executor.Definition(), exact: lowerName == query}
		description := strings.ToLower(entry.definition.Function.Description)
		for _, word := range words {
			if strings.Contains(lowerName, word) {
				entry.nameMatches++
				entry.words++
			} else if strings.Contains(description, word) {
				entry.words++
			}
		}
		if entry.words > 0 {
			matches = append(matches, entry)
		}
	}
	sort.Slice(matches, func(i, j int) bool {
		left, right := &matches[i], &matches[j]
		if left.exact != right.exact {
			return left.exact
		}
		if left.words != right.words {
			return left.words > right.words
		}
		if left.nameMatches != right.nameMatches {
			return left.nameMatches > right.nameMatches
		}
		return left.definition.Function.Name < right.definition.Function.Name
	})

	limit := min(args.Limit, 20)
	if limit <= 0 {
		limit = 5
		if len(matches) > 0 && matches[0].exact {
			limit = 1
		}
	}
	if len(matches) == 0 && len(deferred) > 0 {
		return fmt.Sprintf("no matching connected tools; deferred MCP servers: %s (connect explicitly with load_mcp)", strings.Join(deferred, ", ")), nil
	}

	matches = matches[:min(len(matches), limit)]
	names := make([]string, len(matches))
	changed := false
	for i, entry := range matches {
		name := entry.definition.Function.Name
		names[i] = name
		if a.Registry.Expose(name) {
			changed = true
		}
		run.NoteDiscoveredTool(runCtx, name)
	}
	if changed {
		a.markSystemPromptDirty()
	}
	data, err := json.Marshal(map[string]any{"tools": names})
	return string(data), err
}
