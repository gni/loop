package agent

import (
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	bashtool "github.com/gni/loop/pkg/agent/tool/bash"
	"github.com/gni/loop/pkg/db"
	domaintool "github.com/gni/loop/pkg/domain/tool"
	"github.com/gni/loop/pkg/ui/style"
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

var readOnlyScopedGitSubcommands = map[string]bool{
	"status":    true,
	"diff":      true,
	"log":       true,
	"show":      true,
	"rev-parse": true,
	"ls-files":  true,
	"describe":  true,
	"blame":     true,
	"shortlog":  true,
}

var readOnlyScopedBinaries = map[string]bool{
	"ls":       true,
	"cat":      true,
	"head":     true,
	"tail":     true,
	"rg":       true,
	"grep":     true,
	"tree":     true,
	"wc":       true,
	"diff":     true,
	"stat":     true,
	"file":     true,
	"uname":    true,
	"which":    true,
	"pwd":      true,
	"echo":     true,
	"date":     true,
	"true":     true,
	"false":    true,
	"du":       true,
	"df":       true,
	"realpath": true,
	"dirname":  true,
	"basename": true,
}

func approvalScopeForCall(call db.ToolCall) (key string, label string) {
	name := domaintool.NormalizeName(call.Function.Name)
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
	tokens, ok := bashtool.SplitSimpleCommand(command)
	if !ok || len(tokens) == 0 {
		return "", ""
	}
	bin := strings.TrimSuffix(strings.ToLower(filepath.Base(tokens[0])), ".exe")
	if bin == "" || strings.HasPrefix(bin, "-") {
		return "", ""
	}

	if bin == "git" {
		if len(tokens) < 2 {
			return "", ""
		}
		sub := strings.ToLower(strings.TrimSpace(tokens[1]))
		if !readOnlyScopedGitSubcommands[sub] || hasUnsafeScopedFlag("git", tokens[2:]) {
			return "", ""
		}
		prefix := "git " + sub
		return "bash:" + prefix, fmt.Sprintf("'%s' commands", prefix)
	}
	if readOnlyScopedBinaries[bin] && !hasUnsafeScopedFlag(bin, tokens[1:]) {
		return "bash:" + bin, fmt.Sprintf("'%s' commands", bin)
	}
	return "", ""
}

func hasUnsafeScopedFlag(bin string, args []string) bool {
	for _, arg := range args {
		if arg == "--" {
			break
		}
		if arg == "--output" || strings.HasPrefix(arg, "--output=") {
			return true
		}
		switch bin {
		case "git":
			switch arg {
			case "-D", "--force", "-f", "--hard", "--delete", "--mirror",
				"--ext-diff", "--textconv", "--open-files-in-pager", "-O",
				"--exec", "--upload-pack":
				return true
			}
			for _, prefix := range []string{"-O", "--open-files-in-pager=", "--exec=", "--upload-pack="} {
				if strings.HasPrefix(arg, prefix) {
					return true
				}
			}
		case "rg", "grep":
			if arg == "--pre" || strings.HasPrefix(arg, "--pre=") || arg == "--pre-glob" || strings.HasPrefix(arg, "--pre-glob=") {
				return true
			}
		case "tree":
			if arg == "-o" || strings.HasPrefix(arg, "-o") {
				return true
			}
		}
	}
	return false
}
