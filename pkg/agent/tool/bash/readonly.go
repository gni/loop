package bash

import (
	"path/filepath"
	"strings"

	domaintool "github.com/gni/loop/pkg/domain/tool"
)

// IsReadOnlyArguments reports whether a bash tool invocation is a single
// foreground read-only inspection without shell operators or redirections.
func IsReadOnlyArguments(arguments string) bool {
	cmd, ok := parseForegroundCommand(arguments)
	return ok && IsReadOnlyCommand(cmd)
}

// ExplicitDir returns the trimmed explicit working directory ("dir"/"cwd") from
// bash tool arguments, or "" if none was specified.
func ExplicitDir(arguments string) string {
	var args struct {
		Dir string `json:"dir"`
		Cwd string `json:"cwd"`
	}
	if err := domaintool.ParseToolArguments(arguments, &args, nil); err != nil {
		return ""
	}
	return strings.TrimSpace(domaintool.FirstNonEmpty(args.Dir, args.Cwd))
}

// IsVerificationArguments reports whether a bash tool invocation runs a single
// foreground read-only inspection or non-mutating test/lint/typecheck command.
func IsVerificationArguments(arguments string) bool {
	cmd, ok := parseForegroundCommand(arguments)
	return ok && IsVerificationCommand(cmd)
}

func parseForegroundCommand(arguments string) (string, bool) {
	var args struct {
		Command    string `json:"command"`
		Cmd        string `json:"cmd"`
		Arguments  string `json:"arguments"`
		Background *bool  `json:"background"`
	}
	if err := domaintool.ParseToolArguments(arguments, &args, func(s string) { args.Command = s }); err != nil {
		return "", false
	}
	if args.Background != nil && *args.Background {
		return "", false
	}
	cmd := domaintool.FirstNonEmpty(args.Command, args.Cmd, args.Arguments)
	if _, bg := backgroundCommand(cmd); bg {
		return "", false
	}
	return cmd, true
}

// IsReadOnlyCommand conservatively allows only a single simple inspection
// command with no pipelines, redirections, subshells, or variable expansion.
func IsReadOnlyCommand(command string) bool {
	words, ok := SplitSimpleCommand(command)
	return ok && isReadOnlyWords(words)
}

// IsVerificationCommand conservatively allows a single read-only command or
// standard non-mutating verification command (test, vet, typecheck, lint).
func IsVerificationCommand(command string) bool {
	words, ok := SplitSimpleCommand(command)
	return ok && (isReadOnlyWords(words) || isVerificationWords(words))
}

// SplitSimpleCommand tokenizes a single foreground shell command, rejecting
// pipelines, redirections, subshells, variable expansions, and env prefixes.
func SplitSimpleCommand(raw string) ([]string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.ContainsAny(s, "\r\n") {
		return nil, false
	}
	var words []string
	var cur strings.Builder
	inSingle, inDouble, started := false, false, false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case inSingle:
			if ch == '\'' {
				inSingle = false
			} else {
				cur.WriteByte(ch)
			}
		case inDouble:
			if ch == '"' {
				inDouble = false
			} else if ch == '$' || ch == '`' || ch == '\\' {
				return nil, false
			} else {
				cur.WriteByte(ch)
			}
		default:
			switch ch {
			case ' ', '\t':
				if started {
					words = append(words, cur.String())
					cur.Reset()
					started = false
				}
			case '\'':
				inSingle, started = true, true
			case '"':
				inDouble, started = true, true
			case '|', '&', ';', '<', '>', '(', ')', '{', '}', '$', '`', '\\', '!', '#':
				return nil, false
			default:
				cur.WriteByte(ch)
				started = true
			}
		}
	}
	if inSingle || inDouble {
		return nil, false
	}
	if started {
		words = append(words, cur.String())
	}
	if len(words) == 0 || strings.Contains(words[0], "=") {
		return nil, false
	}
	return words, true
}

var readOnlyCommands = map[string]bool{
	"ls": true, "pwd": true, "cat": true, "head": true, "tail": true,
	"wc": true, "stat": true, "file": true, "uname": true, "whoami": true,
	"id": true, "which": true, "echo": true, "printf": true, "env": true,
	"printenv": true, "grep": true, "rg": true, "fd": true, "fdfind": true,
	"tree": true, "du": true, "df": true, "diff": true, "realpath": true,
	"dirname": true, "basename": true, "date": true,
}

var readOnlyGitSubcommands = map[string]bool{
	"status": true, "diff": true, "log": true, "show": true,
	"rev-parse": true, "ls-files": true, "describe": true,
	"blame": true, "shortlog": true,
}

func isReadOnlyWords(words []string) bool {
	bin := filepath.Base(words[0])
	if hasUnsafeReadOnlyFlag(bin, words[1:]) {
		return false
	}
	if readOnlyCommands[bin] {
		return true
	}
	if bin == "git" {
		sub := gitSubcommand(words[1:])
		return readOnlyGitSubcommands[sub]
	}
	return false
}

func hasUnsafeReadOnlyFlag(bin string, args []string) bool {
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
		case "fd", "fdfind":
			if arg == "-x" || arg == "-X" || arg == "--exec" || strings.HasPrefix(arg, "--exec=") || arg == "--exec-batch" || strings.HasPrefix(arg, "--exec-batch=") {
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

func gitSubcommand(args []string) string {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "-C" || arg == "--git-dir" || arg == "--work-tree" {
			i++
			continue
		}
		if strings.HasPrefix(arg, "-") {
			continue
		}
		return arg
	}
	return ""
}

func hasMutatingFlag(args []string) bool {
	for _, arg := range args {
		switch arg {
		case "-w", "--write", "--fix", "--fix-only", "-i", "--in-place", "--update", "-u":
			return true
		}
	}
	return false
}

func isVerificationWords(words []string) bool {
	if len(words) == 0 || hasMutatingFlag(words[1:]) {
		return false
	}
	bin := filepath.Base(words[0])
	sub := ""
	if len(words) > 1 {
		sub = words[1]
	}
	switch bin {
	case "go":
		return sub == "test" || sub == "vet" || sub == "build" || sub == "list" || sub == "version"
	case "cargo":
		return sub == "test" || sub == "check" || sub == "clippy" || sub == "build"
	case "pytest", "mypy", "pyright":
		return true
	case "ruff":
		return sub == "check"
	case "eslint":
		return true
	case "tsc":
		for _, a := range words[1:] {
			if a == "--noEmit" {
				return true
			}
		}
		return false
	case "npm", "pnpm", "yarn":
		if sub == "test" {
			return true
		}
		if sub == "run" && len(words) >= 3 {
			script := words[2]
			return script == "test" || script == "lint" || script == "typecheck" || script == "check" || script == "build"
		}
	}
	return false
}
