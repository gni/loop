package tool

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"

	filetool "github.com/gni/loop/pkg/agent/tool/file"
	"github.com/gni/loop/pkg/domain/diagnostic"
	domaintool "github.com/gni/loop/pkg/domain/tool"
)

type compiledSchema struct {
	definition string
	schema     *jsonschema.Schema
}

type localSchemaLoader struct{}

func (localSchemaLoader) Load(url string) (any, error) {
	return nil, fmt.Errorf("external schema reference is not registered: %s", url)
}

func (r *ToolRegistry) Prepare(name, arguments string) (ToolExecutor, string, error) {
	if r.IsDisabled(name) {
		return nil, "", fmt.Errorf("tool %q is disabled", name)
	}
	executor, ok := r.Lookup(name)
	if !ok && r.UnknownToolHook != nil {
		executor, ok = r.UnknownToolHook(name)
	}
	if !ok {
		return nil, "", fmt.Errorf("unknown tool: %s", name)
	}
	if len(arguments) > 8<<20 {
		return nil, "", fmt.Errorf("tool arguments exceed 8 MiB")
	}
	value, err := jsonschema.UnmarshalJSON(strings.NewReader(arguments))
	if err != nil {
		return nil, "", &diagnostic.Error{Code: diagnostic.InvalidArguments, Target: name, Cause: fmt.Errorf("invalid JSON tool arguments for %q: %w", name, err)}
	}
	if err := validateArgumentNumbers(value); err != nil {
		return nil, "", fmt.Errorf("tool %q arguments: %w", name, err)
	}
	params := executor.Definition().Function.Parameters
	value, err = normalizeToolArguments(executor.Name(), arguments, value)
	if err != nil {
		return nil, "", &diagnostic.Error{Code: diagnostic.InvalidArguments, Target: name, Cause: fmt.Errorf("tool %q arguments: %w", name, err)}
	}
	value = coerceValueToSchema(value, params)
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, "", err
	}
	definition, err := json.Marshal(params)
	if err != nil {
		return nil, "", fmt.Errorf("tool %q schema: %w", name, err)
	}
	r.mu.Lock()
	cached, exists := r.schemas[executor.Name()]
	if !exists || cached.definition != string(definition) {
		compiler := jsonschema.NewCompiler()
		compiler.DefaultDraft(jsonschema.Draft2020)
		compiler.UseLoader(localSchemaLoader{})
		data, decodeErr := jsonschema.UnmarshalJSON(bytes.NewReader(definition))
		if decodeErr == nil {
			decodeErr = compiler.AddResource("https://loop.invalid/tool.json", data)
		}
		if decodeErr == nil {
			cached.schema, decodeErr = compiler.Compile("https://loop.invalid/tool.json")
		}
		if decodeErr != nil {
			r.mu.Unlock()
			return nil, "", fmt.Errorf("tool %q schema: %w", name, decodeErr)
		}
		cached.definition = string(definition)
		if r.schemas == nil {
			r.schemas = make(map[string]compiledSchema)
		}
		r.schemas[executor.Name()] = cached
	}
	r.mu.Unlock()
	if err := cached.schema.Validate(value); err != nil {
		return nil, "", &diagnostic.Error{Code: diagnostic.InvalidArguments, Target: name, Cause: formatSchemaValidationError(name, err)}
	}
	return executor, string(encoded), nil
}

func formatSchemaValidationError(name string, err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	msg = strings.ReplaceAll(msg, "jsonschema validation failed with 'https://loop.invalid/tool.json#'\n", "")
	msg = strings.ReplaceAll(msg, "jsonschema validation failed with 'https://loop.invalid/tool.json#'", "")
	msg = strings.TrimSpace(msg)
	if msg == "" {
		msg = err.Error()
	}
	return fmt.Errorf("invalid arguments for %q:\n%s", name, msg)
}

func coercePropValue(v any, prop SchemaProp) any {
	s, isStr := v.(string)
	if !isStr {
		if arr, ok := v.([]any); ok && prop.Items != nil {
			out := make([]any, len(arr))
			for i, item := range arr {
				out[i] = coercePropValue(item, *prop.Items)
			}
			return out
		}
		if obj, ok := v.(map[string]any); ok && len(prop.Properties) > 0 {
			for k, child := range obj {
				if childProp, exists := prop.Properties[k]; exists {
					obj[k] = coercePropValue(child, childProp)
				}
			}
			return obj
		}
		return v
	}
	trimmed := strings.TrimSpace(s)
	switch prop.Type {
	case "integer":
		if n, err := strconv.ParseInt(trimmed, 10, 64); err == nil {
			return json.Number(strconv.FormatInt(n, 10))
		}
	case "number":
		if f, err := strconv.ParseFloat(trimmed, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			if json.Valid([]byte(trimmed)) {
				return json.Number(trimmed)
			}
			return f
		}
	case "boolean":
		if b, err := strconv.ParseBool(strings.ToLower(trimmed)); err == nil {
			return b
		}
	case "array":
		if strings.HasPrefix(trimmed, "[") {
			if decoded, err := jsonschema.UnmarshalJSON(strings.NewReader(trimmed)); err == nil {
				if arr, ok := decoded.([]any); ok {
					return coercePropValue(arr, prop)
				}
			}
		}
		if prop.Items != nil && prop.Items.Type == "string" {
			if trimmed == "" {
				return []any{}
			}
			var parts []string
			if strings.Contains(trimmed, "\n") {
				parts = strings.Split(trimmed, "\n")
			} else {
				parts = strings.Split(trimmed, ",")
			}
			arr := make([]any, 0, len(parts))
			for _, part := range parts {
				item := strings.TrimSpace(part)
				for _, prefix := range []string{"- ", "* ", "• "} {
					item = strings.TrimPrefix(item, prefix)
				}
				item = strings.TrimSpace(item)
				if item != "" {
					arr = append(arr, item)
				}
			}
			return arr
		}
	case "object":
		if strings.HasPrefix(trimmed, "{") {
			if decoded, err := jsonschema.UnmarshalJSON(strings.NewReader(trimmed)); err == nil {
				if obj, ok := decoded.(map[string]any); ok {
					return coercePropValue(obj, prop)
				}
			}
		}
	}
	return v
}

// coerceValueToSchema coerces stringified scalars/arrays/objects (common when
// XML attributes or text parameters are mapped to typed tool schemas) into
// the exact JSON types declared by the executor's parameter schema.
func coerceValueToSchema(value any, params JSONSchema) any {
	object, ok := value.(map[string]any)
	if !ok || len(params.Properties) == 0 {
		return value
	}
	for k, v := range object {
		prop, exists := params.Properties[k]
		if !exists {
			continue
		}
		if v == nil {
			delete(object, k)
			continue
		}
		object[k] = coercePropValue(v, prop)
	}
	return object
}

// Keep the existing finite numeric range while preserving exact JSON values.
// Reject underflow as well: treating a tiny nonzero value as zero changes the
// requested operation and can overflow exact arithmetic in schema validation.
func validateArgumentNumbers(value any) error {
	switch value := value.(type) {
	case json.Number:
		number, err := value.Float64()
		mantissa := value.String()
		if end := strings.IndexAny(mantissa, "eE"); end >= 0 {
			mantissa = mantissa[:end]
		}
		if err != nil || number == 0 && strings.ContainsAny(mantissa, "123456789") {
			return fmt.Errorf("numeric argument is outside the supported range")
		}
	case map[string]any:
		for _, item := range value {
			if err := validateArgumentNumbers(item); err != nil {
				return err
			}
		}
	case []any:
		for _, item := range value {
			if err := validateArgumentNumbers(item); err != nil {
				return err
			}
		}
	}
	return nil
}

func normalizeToolArguments(name, arguments string, value any) (any, error) {
	name = domaintool.NormalizeName(name)
	if name == "todo" {
		return normalizeTodoArguments(value), nil
	}
	object, ok := value.(map[string]any)
	if !ok {
		return value, nil
	}
	copyAlias := func(target string, aliases ...string) {
		if _, exists := object[target]; exists {
			return
		}
		for _, alias := range aliases {
			if v, exists := object[alias]; exists {
				object[target] = v
				return
			}
		}
	}
	switch name {
	case "write":
		path, content, err := filetool.ParseWriteArguments(arguments)
		if err != nil {
			return value, err
		}
		return map[string]any{"path": path, "content": content}, nil
	case "edit":
		path, edits, err := filetool.ParseEditArguments(arguments)
		if err != nil {
			return value, err
		}
		updates := make([]any, len(edits))
		for i, edit := range edits {
			update := map[string]any{"oldText": edit.OldText, "newText": edit.NewText}
			if edit.Path != "" && edit.Path != path {
				update["path"] = edit.Path
			}
			updates[i] = update
		}
		// Keep only the canonical request, including per-edit paths.
		return map[string]any{"path": path, "updates": updates}, nil
	case "read", "list_directory":
		path, _ := object["path"].(string)
		if path = filetool.ExtractFilePath(arguments, path); path != "" {
			object["path"] = path
		}
	case "find_files":
		copyAlias("pattern", "glob")
		path, _ := object["path"].(string)
		if path = filetool.ExtractFilePath(arguments, path); path != "" {
			object["path"] = path
		}
	case "bash":
		copyAlias("command", "cmd", "arguments")
		copyAlias("dir", "cwd")
	case "ask_user":
		return normalizeAskUserArguments(object), nil
	case "get_task_status":
		copyAlias("task_id", "id", "task", "taskId")
		copyAlias("task_ids", "ids", "tasks")
		copyAlias("wait_seconds", "wait", "timeout")
	case "stop_task":
		copyAlias("task_id", "id", "task", "taskId")
	case "load_skill":
		copyAlias("name", "skill", "skill_name")
	case "load_mcp":
		copyAlias("name", "server")
		if _, ok := object["name"]; !ok {
			object["name"] = ""
		}
	}
	return object, nil
}

func normalizeAskUserArguments(object map[string]any) map[string]any {
	for k, v := range object {
		if v == nil {
			delete(object, k)
		}
	}
	if _, ok := object["question"]; !ok {
		for _, alias := range []string{"prompt", "text", "message", "query"} {
			if s, ok := object[alias].(string); ok && strings.TrimSpace(s) != "" {
				object["question"] = strings.TrimSpace(s)
				delete(object, alias)
				break
			}
		}
	}
	if _, ok := object["options"]; !ok {
		for _, alias := range []string{"choices", "items", "answers"} {
			if v, exists := object[alias]; exists {
				object["options"] = v
				delete(object, alias)
				break
			}
		}
	}
	if rec, ok := object["recommended"].(string); ok && strings.TrimSpace(rec) == "" {
		delete(object, "recommended")
	}
	rawOpts, hasOpts := object["options"]
	if !hasOpts {
		return object
	}
	var optList []any
	switch typed := rawOpts.(type) {
	case []any:
		optList = typed
	case string:
		trimmed := strings.TrimSpace(typed)
		if trimmed == "" {
			delete(object, "options")
			return object
		}
		if strings.HasPrefix(trimmed, "[") {
			if decoded, err := jsonschema.UnmarshalJSON(strings.NewReader(trimmed)); err == nil {
				if arr, ok := decoded.([]any); ok {
					optList = arr
				}
			}
		}
		if optList == nil {
			for line := range strings.SplitSeq(trimmed, "\n") {
				line = strings.TrimSpace(line)
				for _, prefix := range []string{"- ", "* ", "• "} {
					line = strings.TrimPrefix(line, prefix)
				}
				line = strings.TrimSpace(line)
				if line != "" {
					optList = append(optList, line)
				}
			}
		}
	default:
		return object
	}

	normalized := make([]any, 0, len(optList))
	for _, elem := range optList {
		switch item := elem.(type) {
		case string:
			if label := strings.TrimSpace(item); label != "" {
				normalized = append(normalized, label)
			}
		case map[string]any:
			label := domaintool.ExtractMapString(item, "label", "text", "title", "name", "value", "option")
			if label == "" {
				continue
			}
			text := label
			if desc := domaintool.ExtractMapString(item, "description", "desc", "detail", "details", "help"); desc != "" {
				text = label + ": " + desc
			}
			if rec, ok := item["recommended"].(bool); ok && rec {
				if _, hasRec := object["recommended"]; !hasRec {
					object["recommended"] = label
				}
			}
			normalized = append(normalized, text)
		default:
			if s, ok := stringifyScalar(elem); ok && s != "" {
				normalized = append(normalized, s)
			}
		}
	}
	object["options"] = normalized
	return object
}

func looksLikeMarkdownChecklist(s string) bool {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return false
	}
	if strings.Contains(trimmed, "\n") {
		return true
	}
	for _, prefix := range []string{"- [", "* [", "+ [", "[ ]", "[x]", "[X]", "[>]", "[~]", "[/]"} {
		if strings.HasPrefix(trimmed, prefix) {
			return true
		}
	}
	return false
}

func stringifyScalar(v any) (string, bool) {
	if v == nil {
		return "", false
	}
	switch val := v.(type) {
	case string:
		return strings.TrimSpace(val), true
	case json.Number:
		return strings.TrimSpace(val.String()), true
	case float64, int, int64, uint64:
		return strings.TrimSpace(fmt.Sprintf("%v", val)), true
	default:
		return "", false
	}
}

func todoTaskArrayToMarkdown(list []any) string {
	var lines []string
	for i, elem := range list {
		switch item := elem.(type) {
		case string:
			for _, p := range domaintool.ParseMarkdownTodoLines(item, "task-") {
				lines = append(lines, formatTodoMarkdownLine(p.ID, p.Task, p.Status))
			}
		case map[string]any:
			id, desc, rawStatus := domaintool.ExtractTodoFields(item)
			if desc == "" {
				continue
			}
			if id == "" {
				id = fmt.Sprintf("task-%d", i+1)
			}
			status := "pending"
			if norm, ok := domaintool.NormalizeTodoStatus(rawStatus); ok {
				status = norm
			}
			lines = append(lines, formatTodoMarkdownLine(id, desc, status))
		}
	}
	return strings.Join(lines, "\n")
}

func formatTodoMarkdownLine(id, task, status string) string {
	marker := "[ ]"
	switch status {
	case "completed":
		marker = "[x]"
	case "in_progress":
		marker = "[>]"
	}
	return fmt.Sprintf("- %s %s: %s", marker, id, task)
}

// normalizeTodoArguments canonicalizes todo arguments onto the 2-field schema
// (markdown checklist or action: list|clear), converting legacy task arrays to markdown.
func normalizeTodoArguments(value any) any {
	if arr, ok := value.([]any); ok {
		if len(arr) == 0 {
			return map[string]any{"action": "clear"}
		}
		return map[string]any{"markdown": todoTaskArrayToMarkdown(arr)}
	}
	object, ok := value.(map[string]any)
	if !ok {
		return value
	}
	for k, v := range object {
		if v == nil {
			delete(object, k)
			continue
		}
		if s, ok := v.(string); ok && strings.TrimSpace(s) == "" {
			delete(object, k)
		}
	}
	for _, alias := range []string{"tasks", "todos", "items", "plan", "content", "md"} {
		v, exists := object[alias]
		if !exists {
			continue
		}
		switch typed := v.(type) {
		case []any:
			delete(object, alias)
			if _, hasMD := object["markdown"]; !hasMD {
				if len(typed) == 0 {
					object["action"] = "clear"
				} else if md := todoTaskArrayToMarkdown(typed); md != "" {
					object["markdown"] = md
				}
			}
		case string:
			if alias == "md" || looksLikeMarkdownChecklist(typed) {
				if _, hasMD := object["markdown"]; !hasMD {
					object["markdown"] = typed
				}
				delete(object, alias)
			}
		}
	}
	if rawAction, ok := object["action"].(string); ok {
		switch strings.ToLower(strings.TrimSpace(rawAction)) {
		case "list", "get", "show", "view", "read", "status", "inspect":
			object["action"] = "list"
		case "clear", "empty", "wipe", "reset", "delete_all", "remove_all":
			delete(object, "markdown")
			object["action"] = "clear"
		default:
			if _, hasMD := object["markdown"]; hasMD {
				delete(object, "action")
			}
		}
	}
	return object
}

// CanonicalArguments normalizes model arguments and guard fingerprints. Direct
// tool callers still receive strict schema validation through Prepare.
func CanonicalArguments(name, arguments string) string {
	if len(arguments) > 8<<20 {
		return arguments
	}
	value, err := jsonschema.UnmarshalJSON(strings.NewReader(arguments))
	if err != nil {
		repaired := domaintool.RepairJSON(arguments)
		value, err = jsonschema.UnmarshalJSON(strings.NewReader(repaired))
		if err != nil {
			return arguments
		}
		arguments = repaired
	}
	if normalized, normalizeErr := normalizeToolArguments(name, arguments, value); normalizeErr == nil {
		value = normalized
	}
	// Keep invalid requests invalid while giving their JSON a stable identity.
	// Prepare remains responsible for rejecting conflicting or missing fields.
	encoded, err := json.Marshal(value)
	if err != nil {
		return arguments
	}
	return string(encoded)
}
