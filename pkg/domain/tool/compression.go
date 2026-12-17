package tool

// Builtin tool schemas stay minimal in code: field names, types, and required
// lists describe arguments; validation and error hints live in Go executors.
var compactToolDescriptions = map[string]string{
	"bash":                        "Run shell command (cwd persists; dir scopes one call; background=true tracks task).",
	"list_directory":              "List directory entries.",
	"find_files":                  "Find files by glob.",
	"read":                        "Read file (text or image).",
	"grep":                        "Search file contents (regex; literal=true for fixed text).",
	"write":                       "Create or overwrite file.",
	"edit":                        "Apply exact unique [{oldText, newText}] updates to file.",
	"todo":                        "Manage task plan via markdown checklist ('- [ ] id: task', [>] active, [x] done).",
	"ask_user":                    "Ask user for blocking clarification or approval.",
	"load_skill":                  "Load skill by name, or search metadata by query.",
	"load_mcp":                    "Connect deferred MCP server (omit name to list).",
	"search_tools":                "Discover optional tools by name or query.",
	"list_mcp_resources":          "List MCP resources.",
	"list_mcp_resource_templates": "List MCP resource templates.",
	"read_mcp_resource":           "Read MCP resource by server and URI.",
	"get_task_status":             "Check background task status and output.",
	"stop_task":                   "Stop background task.",
	"subagent":                    "Delegate bounded task to configurable subagent (name, task, task_kind, execution_mode, skills, max_tokens, max_steps).",
	"inspect_subagent":            "List subagent profiles/runs or inspect one run_id transcript.",
}

var compactParameterHints = map[string]map[string]string{
	"ask_user": {
		"recommended": "Exact option label to recommend.",
	},
	"todo": {
		"markdown": "Checklist lines: '- [ ] id: task' ([>] active, [x] done).",
	},
	"search_tools": {
		"limit": "Max results (default 5, max 20; exact match returns 1).",
	},
}

func compactSchemaProp(prop SchemaProp) SchemaProp {
	prop.Description = ""
	prop.Properties = compactSchemaProperties(prop.Properties)
	if prop.Items != nil {
		item := compactSchemaProp(*prop.Items)
		prop.Items = &item
	}
	return prop
}

func compactSchemaProperties(props map[string]SchemaProp) map[string]SchemaProp {
	if props == nil {
		return nil
	}
	copied := make(map[string]SchemaProp, len(props))
	for key, prop := range props {
		copied[key] = compactSchemaProp(prop)
	}
	return copied
}

func CompressToolDefinition(t Tool) Tool {
	canonical := NormalizeName(t.Function.Name)
	compressed := t
	if description, known := compactToolDescriptions[canonical]; known {
		compressed.Function.Description = description
		props := compactSchemaProperties(t.Function.Parameters.Properties)
		for key, hint := range compactParameterHints[canonical] {
			if prop, ok := props[key]; ok {
				prop.Description = hint
				props[key] = prop
			}
		}
		compressed.Function.Parameters.Properties = props
		return compressed
	}
	return t
}

func PrepareToolDefinitions(tools []Tool) []Tool {
	prepared := make([]Tool, len(tools))
	for i, t := range tools {
		prepared[i] = CompressToolDefinition(t)
	}
	return prepared
}
