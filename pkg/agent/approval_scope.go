package agent

import (
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"loop/pkg/agent/tool"
	"loop/pkg/db"
	domaintool "loop/pkg/domain/tool"
	"loop/pkg/ui/style"
)

// ApprovalScope records the user's decision on an interactive tool approval prompt.
type ApprovalScope uint8

const (
	ApprovalDenied ApprovalScope = iota
	ApprovalOnce
	ApprovalScopeRule
	ApprovalSessionAll
)

// ScopedApprovalPresenter is an optional AgentUI capability that offers
// per-tool or per-command-prefix session approvals alongside full session auto-approve.
type ScopedApprovalPresenter interface {
	AskForScopedApproval(w io.Writer, theme style.UITheme, scopeLabel string, allowSession bool) ApprovalScope
}

var subcommandScopedBinaries = map[string]map[string]bool{
	"git": {
		"push": true, "reset": true, "clean": true, "rebase": true,
		"filter-branch": true, "filter-repo": true, "gc": true, "prune": true,
		"remote": true, "config": true, "submodule": true, "bisect": true,
	},
	"go": {
		"install": true, "run": true,
	},
	"cargo": {
		"publish": true, "install": true, "yank": true, "owner": true, "login": true,
	},
	"npm": {
		"publish": true, "unpublish": true, "login": true, "adduser": true, "token": true, "exec": true,
	},
	"pnpm": {
		"publish": true, "dlx": true, "exec": true,
	},
	"yarn": {
		"publish": true, "dlx": true, "exec": true,
	},
	"bun": {
		"publish": true, "x": true, "run": true,
	},
	"docker": {
		"rm": true, "rmi": true, "system": true, "volume": true, "run": true, "exec": true, "push": true,
	},
	"kubectl": {
		"delete": true, "apply": true, "patch": true, "edit": true, "exec": true, "replace": true, "drain": true, "cordon": true,
	},
	"helm": {
		"install": true, "upgrade": true, "uninstall": true, "delete": true, "rollback": true,
	},
	"gh": {
		"auth": true, "repo": true, "release": true, "secret": true, "variable": true, "api": true,
	},
	"make":   {},
	"dotnet": {"publish": true, "nuget": true, "run": true},
	"mvn":    {"deploy": true},
	"gradle": {"publish": true},
	"uv":     {"publish": true, "run": true, "tool": true},
	"pip":    {"uninstall": true},
	"pip3":   {"uninstall": true},
	"mix":    {"hex.publish": true},
}

var singleWordScopedBinaries = map[string]bool{
	"gofmt":         true,
	"goimports":     true,
	"golangci-lint": true,
	"staticcheck":   true,
	"rustfmt":       true,
	"eslint":        true,
	"prettier":      true,
	"tsc":           true,
	"biome":         true,
	"vitest":        true,
	"jest":          true,
	"pytest":        true,
	"ruff":          true,
	"mypy":          true,
	"flake8":        true,
	"black":         true,
	"isort":         true,
	"rspec":         true,
	"rubocop":       true,
	"phpunit":       true,
	"ls":            true,
	"cat":           true,
	"head":          true,
	"tail":          true,
	"rg":            true,
	"grep":          true,
	"tree":          true,
	"wc":            true,
	"diff":          true,
	"stat":          true,
	"file":          true,
	"uname":         true,
	"which":         true,
	"pwd":           true,
	"echo":          true,
	"date":          true,
	"true":          true,
	"false":         true,
}

func approvalScopeForCall(call db.ToolCall) (key string, label string) {
	name := tool.NormalizeName(call.Function.Name)
	if name == "" {
		return "", ""
	}
	if name != "bash" {
		return "tool:" + name, fmt.Sprintf("'%s'", name)
	}
	return bashCommandApprovalScope(call.Function.Arguments)
}

func bashCommandApprovalScope(arguments string) (string, string) {
	var args struct {
		Command   string `json:"command"`
		Cmd       string `json:"cmd"`
		Arguments string `json:"arguments"`
	}
	if err := json.Unmarshal([]byte(arguments), &args); err != nil {
		return "", ""
	}
	command := strings.TrimSpace(domaintool.FirstNonEmpty(args.Command, args.Cmd, args.Arguments))
	if command == "" {
		return "", ""
	}
	if hasUnsafeShellOperator(command) {
		return "", ""
	}
	tokens, err := domaintool.SplitCommandArgs(command)
	if err != nil || len(tokens) == 0 {
		return "", ""
	}
	bin := strings.ToLower(filepath.Base(tokens[0]))
	if bin == "" || strings.Contains(bin, "=") || strings.HasPrefix(bin, "-") {
		return "", ""
	}
	bin = strings.TrimSuffix(bin, ".exe")

	if blockedSubs, isSubcmdCLI := subcommandScopedBinaries[bin]; isSubcmdCLI {
		if len(tokens) < 2 {
			if bin == "make" {
				return "bash:make", "'make' commands"
			}
			return "", ""
		}
		sub := strings.ToLower(strings.TrimSpace(tokens[1]))
		if sub == "" || strings.HasPrefix(sub, "-") || strings.ContainsAny(sub, "/\\=") || blockedSubs[sub] {
			return "", ""
		}
		if bin == "git" && hasDestructiveGitFlag(tokens[2:]) {
			return "", ""
		}
		prefix := bin + " " + sub
		return "bash:" + prefix, fmt.Sprintf("'%s' commands", prefix)
	}
	if singleWordScopedBinaries[bin] {
		return "bash:" + bin, fmt.Sprintf("'%s' commands", bin)
	}
	return "", ""
}

func hasUnsafeShellOperator(command string) bool {
	if strings.ContainsAny(command, ";|&`><\r\n") {
		return true
	}
	if strings.Contains(command, "$(") || strings.Contains(command, "${") {
		return true
	}
	return false
}

func hasDestructiveGitFlag(args []string) bool {
	for _, arg := range args {
		switch arg {
		case "-D", "--force", "-f", "--hard", "--delete", "--mirror":
			return true
		}
	}
	return false
}
