package tool

import (
	"encoding/json"

	domaintool "github.com/gni/loop/pkg/domain/tool"
)

type ExecutionPolicy = domaintool.ExecutionPolicy

var inspectionPolicy = ExecutionPolicy{ReadOnly: true, Parallel: true, RetrySafe: true}
var actionPolicy = ExecutionPolicy{RequiresApproval: true, RequiresPlan: true}

// PolicyForName is the canonical builtin effect table. State-only operations
// such as plan updates stay ordered without requiring filesystem approval.
func PolicyForName(name, arguments string) ExecutionPolicy {
	switch domaintool.NormalizeName(name) {
	case "read", "grep", "find_files", "list_directory", "get_task_status",
		"search_tools", "inspect_subagent", "list_mcp_resources", "list_mcp_resource_templates":
		return inspectionPolicy
	case "ask_user", "load_skill":
		return ExecutionPolicy{ReadOnly: true, RetrySafe: false}
	case "todo":
		var args struct {
			Action string `json:"action"`
		}
		if json.Unmarshal([]byte(arguments), &args) == nil && (args.Action == "list" || args.Action == "get") {
			return ExecutionPolicy{ReadOnly: true, RetrySafe: true}
		}
		return ExecutionPolicy{}
	default:
		return actionPolicy
	}
}

// IsWorkspaceReadOnly reports whether a builtin tool is a strictly read-only
// workspace inspection or skill-loading tool (used by subagent and profile sandboxes).
func IsWorkspaceReadOnly(name string) bool {
	switch domaintool.NormalizeName(name) {
	case "read", "grep", "find_files", "list_directory", "load_skill", "inspect_subagent":
		return true
	default:
		return false
	}
}

func (r *ToolRegistry) Policy(name, arguments string) ExecutionPolicy {
	executor, exists := r.Lookup(name)
	if !exists {
		return actionPolicy
	}
	if provider, ok := executor.(domaintool.PolicyProvider); ok {
		return provider.ExecutionPolicy(arguments)
	}
	policy := PolicyForName(name, arguments)
	// Preserve explicit integration scheduling declarations. They do not grant
	// approval exemptions or establish that repeating the operation is safe.
	if mode, ok := executor.(interface{ ExecutionMode() string }); ok {
		policy.Parallel = mode.ExecutionMode() == "parallel"
	}
	return policy
}
