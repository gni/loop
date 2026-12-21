package render

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	domaintool "github.com/gni/loop/pkg/domain/tool"
)

var (
	reJSONStringKV = regexp.MustCompile(`"([a-zA-Z0-9_]+)"\s*:\s*"((?:\\.|[^"\\])*)"`)

	commandKeys = []string{
		"CommandLine", "command", "cmd", "script", "code", "input",
		"arguments", "args", "c", "exec", "run", "shell", "sh",
	}
	fileTargetKeys = []string{
		"AbsolutePath", "TargetFile", "SearchPath", "DirectoryPath",
		"dirPath", "directory_path", "file_path", "filePath", "file",
		"path", "target", "Target", "target_file", "targetFile",
		"filename", "fileName", "file_name", "filepath", "destination",
		"dest", "output_file", "outfile",
	}
	taskTargetKeys = []string{
		"question", "Question", "prompt", "Prompt", "name",
		"id", "task_id", "taskId", "task", "command", "cmd", "CommandLine",
	}
	fallbackTargetKeys = []string{
		"CommandLine", "command", "query", "Query", "pattern", "prompt", "Prompt",
		"AbsolutePath", "TargetFile", "SearchPath", "DirectoryPath", "dirPath",
		"file_path", "filePath", "file", "path", "target", "Target",
		"target_file", "targetFile", "filename", "fileName", "name", "id",
	}

	todoListKeys = []string{
		"tasks", "todos", "items", "plan", "content", "data", "list", "todo_list",
	}
	argWrapperKeys = []string{"parameters", "params", "input", "arguments", "edit"}
)

func parseToolArgsMap(trimmed string) map[string]any {
	var argsMap map[string]any
	if err := json.Unmarshal([]byte(trimmed), &argsMap); err != nil {
		_ = json.Unmarshal([]byte(RepairArgsJSON(trimmed)), &argsMap)
	}
	return argsMap
}

func extractRawJSONStrings(raw string) map[string]string {
	matches := reJSONStringKV.FindAllStringSubmatch(raw, -1)
	if len(matches) == 0 {
		return nil
	}
	out := make(map[string]string, len(matches))
	for _, m := range matches {
		k := strings.ToLower(m[1])
		if _, exists := out[k]; exists {
			continue
		}
		var unquoted string
		if err := json.Unmarshal([]byte(`"`+m[2]+`"`), &unquoted); err == nil && strings.TrimSpace(unquoted) != "" {
			out[k] = strings.TrimSpace(unquoted)
		} else if trimmed := strings.TrimSpace(m[2]); trimmed != "" {
			out[k] = trimmed
		}
	}
	return out
}

func findMapStringByKeys(m map[string]any, keys []string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func findWrappedMapString(m map[string]any, keys []string) string {
	if m == nil {
		return ""
	}
	if s := findMapStringByKeys(m, keys); s != "" {
		return s
	}
	for _, wrapper := range argWrapperKeys {
		if subMap, ok := m[wrapper].(map[string]any); ok {
			if s := findMapStringByKeys(subMap, keys); s != "" {
				return s
			}
		}
	}
	return ""
}

func extractTodoTargetFromMap(argsMap map[string]any) string {
	if argsMap == nil {
		return ""
	}
	if md, ok := argsMap["markdown"].(string); ok && strings.TrimSpace(md) != "" {
		items := domaintool.ParseMarkdownTodoLines(md, "task-")
		var firstPending string
		for _, item := range items {
			if item.Status == "in_progress" && item.Task != "" {
				return item.Task
			}
			if firstPending == "" && item.Status != "completed" && item.Task != "" {
				firstPending = item.Task
			}
		}
		if firstPending != "" {
			return firstPending
		}
		if len(items) > 0 {
			return items[0].Task
		}
	}
	for _, key := range todoListKeys {
		taskList, ok := argsMap[key].([]any)
		if !ok {
			continue
		}
		var inProgressTask, firstPendingTask string
		for _, item := range taskList {
			switch m := item.(type) {
			case map[string]any:
				_, taskDesc, status := domaintool.ExtractTodoFields(m)
				if strings.EqualFold(status, "in_progress") && taskDesc != "" {
					inProgressTask = taskDesc
					break
				}
				if firstPendingTask == "" && taskDesc != "" {
					firstPendingTask = taskDesc
				}
			case string:
				if firstPendingTask == "" && strings.TrimSpace(m) != "" {
					firstPendingTask = strings.TrimSpace(m)
				}
			}
			if inProgressTask != "" {
				break
			}
		}
		if inProgressTask != "" {
			return inProgressTask
		}
		if firstPendingTask != "" {
			return firstPendingTask
		}
	}
	action := strings.ToLower(domaintool.ExtractMapString(argsMap, "action", "op", "operation", "command"))
	id, desc, status := domaintool.ExtractTodoFields(argsMap)
	if desc != "" {
		return desc
	}
	if id != "" {
		if status != "" {
			return fmt.Sprintf("%s -> %s", id, status)
		}
		if action != "" {
			return fmt.Sprintf("%s %s", action, id)
		}
		return id
	}
	return action
}

func ExtractToolTarget(toolName string, argsJSON string) string {
	toolName = domaintool.NormalizeName(toolName)
	trimmed := strings.TrimSpace(argsJSON)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, "\"") && strings.HasSuffix(trimmed, "\"") && len(trimmed) >= 2 {
		var unquoted string
		if err := json.Unmarshal([]byte(trimmed), &unquoted); err == nil && strings.TrimSpace(unquoted) != "" {
			return strings.TrimSpace(unquoted)
		}
	}

	argsMap := parseToolArgsMap(trimmed)
	var regexPairs map[string]string

	getString := func(keys ...string) string {
		if s := findWrappedMapString(argsMap, keys); s != "" {
			return s
		}
		if regexPairs == nil {
			regexPairs = extractRawJSONStrings(trimmed)
		}
		for _, key := range keys {
			if v := regexPairs[strings.ToLower(key)]; v != "" {
				return v
			}
		}
		return ""
	}

	if IsCommandLikeTool(toolName) {
		if c := getString(commandKeys...); c != "" {
			return c
		}
		if len(argsMap) == 1 {
			for _, v := range argsMap {
				if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
					return strings.TrimSpace(s)
				}
			}
		}
		if !strings.HasPrefix(trimmed, "{") && !strings.HasPrefix(trimmed, "[") {
			return trimmed
		}
	}

	if strings.Contains(toolName, "grep") || strings.Contains(toolName, "search") || strings.Contains(toolName, "find") || strings.Contains(toolName, "query") {
		q := getString("pattern", "Query", "query")
		p := getString("SearchPath", "path", "DirectoryPath", "dirPath")
		if q != "" && p != "" {
			if wd, err := os.Getwd(); err == nil {
				if rel, err := filepath.Rel(wd, p); err == nil {
					p = rel
				}
			}
			return fmt.Sprintf("%s (in %s)", q, p)
		}
		return domaintool.FirstNonEmpty(q, p)
	}

	if strings.Contains(toolName, "file") || strings.Contains(toolName, "dir") || strings.Contains(toolName, "read") || strings.Contains(toolName, "write") || strings.Contains(toolName, "edit") || strings.Contains(toolName, "replace") || toolName == "ls" || toolName == "view" {
		if p := getString(fileTargetKeys...); p != "" {
			return p
		}
	}

	if strings.Contains(toolName, "task") || strings.Contains(toolName, "ask") || strings.Contains(toolName, "permission") {
		if p := getString(taskTargetKeys...); p != "" {
			return p
		}
		if toolName == "get_task_status" {
			for _, key := range []string{"task_ids", "ids", "tasks"} {
				if raw, ok := argsMap[key].([]any); ok && len(raw) > 0 {
					var ids []string
					for _, item := range raw {
						if s := strings.TrimSpace(fmt.Sprint(item)); s != "" {
							ids = append(ids, s)
						}
					}
					if len(ids) > 0 {
						return strings.Join(ids, ", ")
					}
				}
			}
			return "all"
		}
	}

	if toolName == "subagent" {
		name := domaintool.FirstNonEmpty(getString("name", "profile"), "worker")
		var tags []string
		if kind := getString("task_kind", "kind"); kind != "" {
			tags = append(tags, kind)
		}
		if mode := getString("execution_mode", "mode"); mode != "" && mode != "inherit" {
			tags = append(tags, mode)
		}
		if prov := getString("provider"); prov != "" {
			tags = append(tags, "@"+prov)
		}
		if rawTok, ok := argsMap["max_tokens"].(float64); ok && rawTok > 0 {
			tok := int(rawTok)
			if tok >= 1000 {
				tags = append(tags, fmt.Sprintf("%.1fk tok", float64(tok)/1000.0))
			} else {
				tags = append(tags, fmt.Sprintf("%d tok", tok))
			}
		}
		for _, key := range []string{"skills", "skill_names"} {
			if rawSkills, ok := argsMap[key].([]any); ok && len(rawSkills) > 0 {
				var names []string
				for _, item := range rawSkills {
					if s := strings.TrimSpace(fmt.Sprint(item)); s != "" {
						names = append(names, s)
					}
				}
				if len(names) > 0 {
					tags = append(tags, "skills:"+strings.Join(names, ","))
				}
				break
			}
		}
		if len(tags) > 0 {
			return fmt.Sprintf("%s [%s]", name, strings.Join(tags, " · "))
		}
		return name
	}

	if toolName == "inspect_subagent" {
		if id := getString("run_id", "id", "name"); id != "" {
			return id
		}
		return "profiles & runs"
	}

	if strings.Contains(toolName, "todo") || strings.Contains(toolName, "plan") {
		return extractTodoTargetFromMap(argsMap)
	}

	return getString(fallbackTargetKeys...)
}
