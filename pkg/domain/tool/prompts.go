package tool

import (
	"regexp"
	"strconv"
	"strings"
)

// CompressionPrompt guides conversation compaction without external prompt files.
const CompressionPrompt = `Compact this coding-agent transcript into a concise continuity summary under 3,500 chars with exact sections:
1. Goals & constraints: user requests, rules, exclusions.
2. Changes & decisions: design choices and applied edits with exact file paths and symbols.
3. Verified evidence: commands run and outcomes; mark anything unconfirmed as unverified.
4. Active state: completed vs pending work, active todo IDs, running background task IDs.
5. Next steps: smallest concrete actions to continue without repeating finished work.

Keep paths, errors, APIs, and IDs exact. Omit raw tool dumps, secrets, and long code blocks. Never claim unverified success. No preamble.

Transcript:
%s`

type PromptTemplate struct {
	Name        string
	Description string
	Content     string
	FilePath    string
}

var argPattern = regexp.MustCompile(`\$\{(\d+|ARGUMENTS|@):-([^}]*)\}|\$\{@:(\d+)(?::(\d+))?\}|\$(ARGUMENTS|@|\d+)`)

func SubstituteArgs(content string, args []string) string {
	all := strings.Join(args, " ")
	return argPattern.ReplaceAllStringFunc(content, func(m string) string {
		parts := argPattern.FindStringSubmatch(m)
		if parts[1] != "" {
			var v string
			if parts[1] == "@" || parts[1] == "ARGUMENTS" {
				v = all
			} else if n, _ := strconv.Atoi(parts[1]); n > 0 && n <= len(args) {
				v = args[n-1]
			}
			if v == "" {
				return parts[2]
			}
			return v
		}
		if parts[3] != "" {
			start := 0
			if n, _ := strconv.Atoi(parts[3]); n > 0 {
				start = n - 1
			}
			if start >= len(args) {
				return ""
			}
			slice := args[start:]
			if parts[4] != "" {
				if l, _ := strconv.Atoi(parts[4]); l >= 0 && l < len(slice) {
					slice = slice[:l]
				}
			}
			return strings.Join(slice, " ")
		}
		switch parts[5] {
		case "@", "ARGUMENTS":
			return all
		default:
			if n, _ := strconv.Atoi(parts[5]); n > 0 && n <= len(args) {
				return args[n-1]
			}
			return ""
		}
	})
}
