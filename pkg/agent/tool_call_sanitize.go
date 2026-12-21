package agent

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"

	filetool "github.com/gni/loop/pkg/agent/tool/file"
	"github.com/gni/loop/pkg/db"
	domaintool "github.com/gni/loop/pkg/domain/tool"
)

var (
	// Matches unmistakable multi-tag XML tool-call parser bleeds emitted by
	// broken server-side Qwen/XML tool parsers (for example:
	// `</parameter></think><tool_call><function=bash><parameter=command>...`
	// or trailing `</parameter></function></tool_call>`).
	xmlToolBleedRegex = regexp.MustCompile(`(?is)</parameter>\s*(?:</function>|(?:</think>\s*)?<tool_call>|<(?:function|parameter)=|</tool_call>)|</function>\s*(?:</tool_call>|(?:</think>\s*)?<tool_call>)|(?:\r?\n|\s)*</parameter>(?:\s*</function>)?(?:\s*</tool_call>)?(?:\s*</think>)?\s*$`)

	// Used only to neutralize raw XML tool/thinking tags inside historical
	// tool error messages so they cannot corrupt future chat-template renders.
	xmlErrorTagNeutralizer = regexp.MustCompile(`(?i)</?(?:tool_call|function(?:=[^>\s]*)?|parameter(?:=[^>\s]*)?|think)>`)

	toolArgWrapperKeys = []string{"input", "parameters", "arguments", "read", "write", "edit", "params", "tool_input"}
)

func sanitizeProviderCalls(calls map[int]*db.ToolCall) {
	for _, call := range calls {
		if call == nil {
			continue
		}
		if cleaned, changed := sanitizeToolCallArguments(call.Function.Name, call.Function.Arguments); changed {
			call.Function.Arguments = cleaned
		}
	}
}

// sanitizeToolCallArguments repairs tool arguments corrupted by server-side
// XML or JSON tool-call parser bleeds without altering legitimate file contents or code.
func sanitizeToolCallArguments(name, arguments string) (string, bool) {
	if !strings.Contains(arguments, "<") &&
		!strings.Contains(arguments, `\"`) &&
		!strings.Contains(arguments, "tool_uses") &&
		!strings.Contains(arguments, "recipient_name") {
		return arguments, false
	}
	trimmed := strings.TrimSpace(arguments)
	if !strings.HasPrefix(trimmed, "{") {
		return arguments, false
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil || obj == nil {
		return arguments, false
	}
	normName := domaintool.NormalizeName(name)
	if !sanitizeToolArgObject(normName, obj) {
		return arguments, false
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(obj); err != nil {
		return arguments, false
	}
	return strings.TrimRight(buf.String(), "\n"), true
}

func sanitizeToolArgObject(normName string, obj map[string]any) bool {
	changed := false
	for k, v := range obj {
		if strVal, ok := v.(string); ok {
			if cleaned, ok := sanitizeToolArgField(normName, k, strVal); ok {
				obj[k] = cleaned
				changed = true
			}
			continue
		}
		if sub, ok := v.(map[string]any); ok && isWrapperArgKey(k) {
			if sanitizeToolArgObject(normName, sub) {
				changed = true
			}
		}
	}
	return changed
}

func sanitizeToolArgField(normName, key, val string) (string, bool) {
	if !strings.ContainsAny(val, "<\"") {
		return val, false
	}
	lowerKey := strings.ToLower(strings.TrimSpace(key))
	switch normName {
	case "read", "list_directory", "write", "edit", "delete":
		if isPathArgKey(key, lowerKey) {
			return filetool.SanitizeLeakedToolPath(val)
		}
	case "find_files", "grep":
		if isPathArgKey(key, lowerKey) {
			return filetool.SanitizeLeakedToolPath(val)
		}
		if lowerKey == "pattern" || lowerKey == "glob" || lowerKey == "query" {
			return stripXMLToolBleed(val)
		}
	case "bash":
		if lowerKey == "dir" || lowerKey == "cwd" || isPathArgKey(key, lowerKey) {
			return filetool.SanitizeLeakedToolPath(val)
		}
		if lowerKey == "command" || lowerKey == "cmd" {
			return stripXMLToolBleed(val)
		}
	case "load_skill", "load_mcp":
		switch lowerKey {
		case "name", "skill", "skill_name", "server":
			return filetool.SanitizeLeakedToolPath(val)
		}
	case "get_task_status", "stop_task":
		switch lowerKey {
		case "task_id", "id", "task", "taskid":
			return filetool.SanitizeLeakedToolPath(val)
		}
	}
	return val, false
}

func isPathArgKey(key, lowerKey string) bool {
	if filetool.IsFilePathKey(key) {
		return true
	}
	switch lowerKey {
	case "dir", "dir_path", "directory", "cwd":
		return true
	default:
		return false
	}
}

func isWrapperArgKey(key string) bool {
	for _, w := range toolArgWrapperKeys {
		if strings.EqualFold(key, w) {
			return true
		}
	}
	return false
}

func stripXMLToolBleed(val string) (string, bool) {
	loc := xmlToolBleedRegex.FindStringIndex(val)
	if loc == nil {
		return val, false
	}
	return strings.TrimRight(val[:loc[0]], " \t\r\n"), true
}

// Only inspect the ASCII error marker. A successful tool result can contain
// an entire source file, including many capital letters and angle brackets.
func hasPrefixFold(text, prefix string) bool {
	return len(text) >= len(prefix) && strings.EqualFold(text[:len(prefix)], prefix)
}

// sanitizeHistoricalToolError neutralizes leaked XML tool-call tags inside
// historical failed tool outputs before resending conversation history to the
// model so broken server-side XML echoes cannot poison subsequent turns.
func sanitizeHistoricalToolError(content string, isError bool) string {
	if !strings.Contains(content, "<") {
		return content
	}
	trimmed := strings.TrimSpace(content)
	looksLikeError := isError ||
		hasPrefixFold(trimmed, "error:") ||
		hasPrefixFold(trimmed, "error [") ||
		hasPrefixFold(trimmed, "[error")
	if !looksLikeError || !xmlToolBleedRegex.MatchString(content) {
		return content
	}
	return xmlErrorTagNeutralizer.ReplaceAllString(content, "[malformed-tag]")
}
