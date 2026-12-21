package file

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	domaintool "github.com/gni/loop/pkg/domain/tool"
)

func argumentString(m map[string]any, keys []string) (string, bool, error) {
	var result string
	found := false
	for _, key := range keys {
		v, exists := m[key]
		if !exists {
			continue
		}
		s, ok := v.(string)
		if !ok {
			return "", false, fmt.Errorf("%s must be a string", key)
		}
		if found && s != result {
			return "", false, fmt.Errorf("conflicting aliases for %s", keys[0])
		}
		result, found = s, true
	}
	return result, found, nil
}

type ReplaceEdit struct {
	OldText                  string `json:"oldText,omitempty"`
	NewText                  string `json:"newText"`
	OldTextSnake             string `json:"old_text,omitempty"`
	NewTextSnake             string `json:"new_text,omitempty"`
	OldString                string `json:"old_string,omitempty"`
	NewString                string `json:"new_string,omitempty"`
	TargetContent            string `json:"targetContent,omitempty"`
	TargetContentSnake       string `json:"target_content,omitempty"`
	TargetContentPascal      string `json:"TargetContent,omitempty"`
	ReplacementContent       string `json:"replacementContent,omitempty"`
	ReplacementContentSnake  string `json:"replacement_content,omitempty"`
	ReplacementContentPascal string `json:"ReplacementContent,omitempty"`
	Search                   string `json:"search,omitempty"`
	Replace                  string `json:"replace,omitempty"`
	Old                      string `json:"old,omitempty"`
	New                      string `json:"new,omitempty"`
	OldStr                   string `json:"old_str,omitempty"`
	NewStr                   string `json:"new_str,omitempty"`
	Instruction              string `json:"instruction,omitempty"`
	Instructions             string `json:"instructions,omitempty"`
	Description              string `json:"description,omitempty"`
	Path                     string `json:"path,omitempty"`
	File                     string `json:"file,omitempty"`
	FilePath                 string `json:"file_path,omitempty"`
	TargetFile               string `json:"target_file,omitempty"`
}

func (e ReplaceEdit) EffectiveOldText() string {
	return domaintool.FirstNonEmpty(
		e.OldText, e.OldTextSnake, e.OldString,
		e.TargetContent, e.TargetContentSnake, e.TargetContentPascal,
		e.Search, e.Old, e.OldStr,
	)
}

func (e ReplaceEdit) EffectiveNewText() string {
	return domaintool.FirstNonEmpty(
		e.NewText, e.NewTextSnake, e.NewString,
		e.ReplacementContent, e.ReplacementContentSnake, e.ReplacementContentPascal,
		e.Replace, e.New, e.NewStr,
	)
}

var (
	pathKeyRegex    = regexp.MustCompile(`"(?i)(?:path|filePath|file_path|targetFile|target_file|TargetFile|fileName|file_name|filename|file|target|AbsolutePath|absolute_path|write_path|writePath)"\s*:\s*"([^"]+)"`)
	leakedPathMarks = []string{
		"</parameter>",
		"</function>",
		"</tool_call>",
		"<tool_call>",
		"<function=",
		"<parameter=",
		"</think>",
		"<think>",
	}
	leakedJSONPathMarks = []string{
		`", "path":`,
		`","path":`,
		`", "file_path":`,
		`","file_path":`,
		`"tool_uses"`,
		`"recipient_name`,
		`{"parameters":`,
		`"parameters": {`,
		`"}}`,
	}
	pathMapKeys = []string{
		"path", "Path", "file_path", "filePath", "FilePath",
		"target_file", "targetFile", "TargetFile",
		"filename", "fileName", "FileName", "file_name",
		"file", "File", "target", "Target",
		"AbsolutePath", "absolute_path", "absolutepath",
		"write_path", "writePath", "WritePath",
		"dest", "destination", "dest_file", "location", "uri", "URI",
	}
	wrapperKeys  = []string{"input", "parameters", "arguments", "edit", "write", "read", "params", "tool_input"}
	editListKeys = []string{"updates", "edits", "replacements"}
	oldTextKeys  = []string{"oldText", "old_text", "oldTextSnake", "old_string", "oldString", "targetContent", "target_content", "TargetContent", "search", "old", "old_str", "oldStr"}
	newTextKeys  = []string{"newText", "new_text", "newTextSnake", "new_string", "newString", "replacementContent", "replacement_content", "ReplacementContent", "replace", "new", "new_str", "newStr"}
	contentKeys  = []string{"content", "Content", "code_content", "codeContent", "CodeContent", "write_content", "writeContent", "file_content", "fileContent", "text", "Text", "body", "Body", "data", "Data", "contents", "Contents"}
)

func parseGenericJSON(trimmed string) (map[string]any, []any) {
	if strings.HasPrefix(trimmed, "[") {
		var slice []any
		if err := json.Unmarshal([]byte(trimmed), &slice); err == nil && len(slice) > 0 {
			return nil, slice
		}
		if repaired := domaintool.RepairJSON(trimmed); repaired != trimmed {
			if err := json.Unmarshal([]byte(repaired), &slice); err == nil && len(slice) > 0 {
				return nil, slice
			}
		}
		return nil, nil
	}
	if strings.HasPrefix(trimmed, "{") {
		var m map[string]any
		if err := json.Unmarshal([]byte(trimmed), &m); err == nil && m != nil {
			return m, nil
		}
		if repaired := domaintool.RepairJSON(trimmed); repaired != trimmed {
			if err := json.Unmarshal([]byte(repaired), &m); err == nil && m != nil {
				return m, nil
			}
		}
	}
	return nil, nil
}

func ExtractWrappedFloats(rawJSON string, keys ...string) map[string]float64 {
	generic, _ := parseGenericJSON(strings.TrimSpace(rawJSON))
	if generic == nil {
		return nil
	}
	out := make(map[string]float64, len(keys))
	for _, w := range wrapperKeys {
		sub, ok := generic[w].(map[string]any)
		if !ok {
			continue
		}
		for _, k := range keys {
			if _, exists := out[k]; !exists {
				if val, ok := sub[k].(float64); ok && val != 0 {
					out[k] = val
				}
			}
		}
	}
	return out
}

// IsFilePathKey recognizes the same filename aliases used by file execution.
func IsFilePathKey(key string) bool {
	for _, candidate := range pathMapKeys {
		if strings.EqualFold(key, candidate) {
			return true
		}
	}
	return false
}

// HasLeakedToolMarkup reports whether s contains raw model XML tool-call or
// thinking tags that can never appear in a real file path.
func HasLeakedToolMarkup(s string) bool {
	return earliestLeakedToolMarkup(s) >= 0
}

func earliestLeakedToolMarkup(s string) int {
	hasAngle := strings.Contains(s, "<")
	hasQuote := strings.Contains(s, "\"")
	if !hasAngle && !hasQuote {
		return -1
	}
	lower := strings.ToLower(s)
	earliest := -1
	if hasAngle {
		for _, mark := range leakedPathMarks {
			if idx := strings.Index(lower, mark); idx >= 0 && (earliest < 0 || idx < earliest) {
				earliest = idx
			}
		}
	}
	if hasQuote {
		for _, mark := range leakedJSONPathMarks {
			if idx := strings.Index(lower, mark); idx >= 0 && (earliest < 0 || idx < earliest) {
				earliest = idx
			}
		}
	}
	return earliest
}

// SanitizeLeakedToolPath strips leaked XML tool-call or thinking markup from a
// path/scalar argument produced by a broken server-side XML tool parser (for
// example: `languages/pyproject.toml"\n</parameter></think><tool_call>...`).
// Returns the cleaned value and whether any leaked markup was removed.
func SanitizeLeakedToolPath(raw string) (string, bool) {
	idx := earliestLeakedToolMarkup(raw)
	if idx < 0 {
		return raw, false
	}
	prefix := strings.TrimSpace(raw[:idx])
	if nl := strings.IndexAny(prefix, "\r\n"); nl >= 0 {
		prefix = strings.TrimSpace(prefix[:nl])
	}
	prefix = trimStrayBoundaryQuotes(prefix)
	return prefix, true
}

func trimStrayBoundaryQuotes(s string) string {
	for s != "" {
		trimmed := strings.TrimSpace(s)
		if len(trimmed) >= 2 {
			first, last := trimmed[0], trimmed[len(trimmed)-1]
			if (first == '"' && last == '"') || (first == '\'' && last == '\'') || (first == '`' && last == '`') {
				s = strings.TrimSpace(trimmed[1 : len(trimmed)-1])
				continue
			}
		}
		if strings.HasSuffix(trimmed, "\"") && !strings.HasPrefix(trimmed, "\"") {
			s = strings.TrimSpace(strings.TrimSuffix(trimmed, "\""))
			continue
		}
		if strings.HasSuffix(trimmed, "'") && !strings.HasPrefix(trimmed, "'") {
			s = strings.TrimSpace(strings.TrimSuffix(trimmed, "'"))
			continue
		}
		if strings.HasPrefix(trimmed, "\"") && !strings.HasSuffix(trimmed, "\"") {
			s = strings.TrimSpace(strings.TrimPrefix(trimmed, "\""))
			continue
		}
		if strings.HasPrefix(trimmed, "'") && !strings.HasSuffix(trimmed, "'") {
			s = strings.TrimSpace(strings.TrimPrefix(trimmed, "'"))
			continue
		}
		return trimmed
	}
	return ""
}

// SanitizeErrorPathSnippet formats a path safely for single-line diagnostics.
func SanitizeErrorPathSnippet(path string, maxRunes int) string {
	cleaned := strings.Join(strings.Fields(path), " ")
	if maxRunes <= 0 {
		return cleaned
	}
	runes := []rune(cleaned)
	if len(runes) > maxRunes {
		return string(runes[:maxRunes]) + "..."
	}
	return cleaned
}

func ExtractFilePath(rawJSON string, candidatePaths ...string) string {
	for _, p := range candidatePaths {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			if cleaned, leaked := SanitizeLeakedToolPath(trimmed); leaked {
				if cleaned != "" {
					return cleaned
				}
				continue
			}
			return trimmed
		}
	}

	trimmedJSON := strings.TrimSpace(rawJSON)
	if trimmedJSON == "" {
		return ""
	}

	genericMap, genericSlice := parseGenericJSON(trimmedJSON)
	if len(genericSlice) > 0 {
		if firstItem, ok := genericSlice[0].(map[string]any); ok {
			if p := findPathInGenericMap(firstItem); p != "" {
				if cleaned, leaked := SanitizeLeakedToolPath(p); leaked {
					return cleaned
				}
				return p
			}
		}
	}
	if genericMap != nil {
		if p := findPathInGenericMap(genericMap); p != "" {
			if cleaned, leaked := SanitizeLeakedToolPath(p); leaked {
				return cleaned
			}
			return p
		}
	}

	if matches := pathKeyRegex.FindStringSubmatch(trimmedJSON); len(matches) > 1 {
		if res := strings.TrimSpace(matches[1]); res != "" {
			if cleaned, leaked := SanitizeLeakedToolPath(res); leaked {
				return cleaned
			}
			return res
		}
	}

	if !strings.HasPrefix(trimmedJSON, "{") && !strings.HasPrefix(trimmedJSON, "[") {
		cleaned := strings.Trim(trimmedJSON, "\"'` \t\r\n")
		if stripped, leaked := SanitizeLeakedToolPath(cleaned); leaked {
			cleaned = stripped
		}
		if cleaned != "" && !strings.ContainsAny(cleaned, "\n\r{}[]") {
			return cleaned
		}
	}

	return ""
}

func findPathInGenericMap(m map[string]any) string {
	if s := findTrimmedStringInMap(m, pathMapKeys...); s != "" {
		return s
	}
	for _, w := range wrapperKeys {
		if subMap, ok := m[w].(map[string]any); ok {
			if p := findPathInGenericMap(subMap); p != "" {
				return p
			}
		}
	}
	for _, lk := range editListKeys {
		switch val := m[lk].(type) {
		case []any:
			if len(val) > 0 {
				if firstItem, ok := val[0].(map[string]any); ok {
					if p := findPathInGenericMap(firstItem); p != "" {
						return p
					}
				}
			}
		case map[string]any:
			if p := findPathInGenericMap(val); p != "" {
				return p
			}
		}
	}
	return ""
}

func ExtractFileContent(rawJSON string, candidateContents ...string) (string, bool) {
	for _, c := range candidateContents {
		if c != "" {
			return c, true
		}
	}
	if genericMap, _ := parseGenericJSON(strings.TrimSpace(rawJSON)); genericMap != nil {
		return findContentInGenericMap(genericMap)
	}
	return "", false
}

func findContentInGenericMap(m map[string]any) (string, bool) {
	for _, k := range contentKeys {
		if s, ok := m[k].(string); ok {
			return s, true
		}
	}
	for _, w := range wrapperKeys {
		if subMap, ok := m[w].(map[string]any); ok {
			if c, ok := findContentInGenericMap(subMap); ok {
				return c, true
			}
		}
	}
	return "", false
}

func findTrimmedStringInMap(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}
