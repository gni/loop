package todo

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	domaintool "github.com/gni/loop/pkg/domain/tool"
)

type todoTool struct {
	mu    sync.Mutex
	items []domaintool.TodoItem
}

func NewTodoTool() domaintool.ToolExecutor {
	return &todoTool{}
}

func (t *todoTool) Name() string { return "todo" }

func (t *todoTool) Definition() domaintool.Tool {
	return domaintool.Tool{
		Type: "function",
		Function: domaintool.FunctionDefinition{
			Name:        "todo",
			Description: "Manage a task plan via markdown checklist ('- [ ] id: task', [>] active, [x] done). At most one task may be active.",
			Parameters: domaintool.JSONSchema{
				Type: "object",
				Properties: map[string]domaintool.SchemaProp{
					"markdown": domaintool.StringProp("Complete checklist lines: '- [ ] id: task' ([>] active, [x] done). Replaces the plan."),
					"action":   {Type: "string", Description: "Optional: 'list' to view the current plan, 'clear' to empty it.", Enum: []string{"list", "clear"}},
				},
			},
		},
	}
}

func (t *todoTool) Execute(ctx domaintool.AgentContext, arguments string) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	var currentTasks []domaintool.TodoItem
	if ts, ok := ctx.(domaintool.TodoState); ok {
		currentTasks = append([]domaintool.TodoItem(nil), ts.GetTodos()...)
	} else {
		currentTasks = append([]domaintool.TodoItem(nil), t.items...)
	}

	validated, listOutput, err := t.preparePlan(currentTasks, arguments)
	if err != nil {
		return "", err
	}
	if validated == nil {
		return listOutput, nil
	}

	if ts, ok := ctx.(domaintool.TodoState); ok {
		if err := ts.SetTodos(validated); err != nil {
			return "", fmt.Errorf("failed to store todo state: %w", err)
		}
	} else {
		t.items = append([]domaintool.TodoItem(nil), validated...)
	}
	return formatCounts(validated), nil
}

// ReplayPlan applies saved todo arguments to a plan without side effects.
func ReplayPlan(current []domaintool.TodoItem, arguments string) ([]domaintool.TodoItem, error) {
	original := append([]domaintool.TodoItem(nil), current...)
	updated, _, err := (&todoTool{}).preparePlan(append([]domaintool.TodoItem(nil), current...), arguments)
	if err != nil || updated == nil {
		return original, err
	}
	return updated, nil
}

func (t *todoTool) preparePlan(currentTasks []domaintool.TodoItem, arguments string) ([]domaintool.TodoItem, string, error) {
	trimmed := strings.TrimSpace(arguments)
	if trimmed == "" || trimmed == "{}" {
		return nil, formatList(currentTasks), nil
	}
	if !strings.HasPrefix(trimmed, "{") && !strings.HasPrefix(trimmed, "[") {
		items := domaintool.ParseMarkdownTodoLines(trimmed, "task-")
		if len(items) == 0 {
			return nil, "", invalidArguments(errors.New("markdown checklist is empty"))
		}
		validated, err := validateTodoItems(items)
		return validated, "", err
	}

	var items []domaintool.TodoItem
	if strings.HasPrefix(trimmed, "[") {
		if err := json.Unmarshal([]byte(trimmed), &items); err != nil {
			return nil, "", invalidArguments(err)
		}
		if len(items) == 0 {
			return []domaintool.TodoItem{}, "", nil
		}
		validated, err := validateTodoItems(items)
		return validated, "", err
	}

	var req struct {
		Markdown string                `json:"markdown"`
		Action   string                `json:"action"`
		Tasks    []domaintool.TodoItem `json:"tasks"`
		TaskID   string                `json:"task_id"`
		Task     string                `json:"task"`
		Status   string                `json:"status"`
	}
	if err := json.Unmarshal([]byte(trimmed), &req); err != nil {
		return nil, "", invalidArguments(err)
	}

	action := strings.ToLower(strings.TrimSpace(req.Action))
	switch action {
	case "list":
		return nil, formatList(currentTasks), nil
	case "clear":
		return []domaintool.TodoItem{}, "", nil
	}

	if strings.TrimSpace(req.Markdown) != "" {
		items = domaintool.ParseMarkdownTodoLines(req.Markdown, "task-")
		if len(items) == 0 {
			return nil, "", invalidArguments(errors.New("markdown checklist is empty"))
		}
		validated, err := validateTodoItems(items)
		return validated, "", err
	}

	// Legacy session replay support for historical JSON tasks / single-item actions.
	if req.Tasks != nil {
		if len(req.Tasks) == 0 {
			return []domaintool.TodoItem{}, "", nil
		}
		validated, err := validateTodoItems(req.Tasks)
		return validated, "", err
	}
	if action == "update" || action == "add" || action == "remove" {
		updated, err := applyLegacyAction(currentTasks, action, req.TaskID, req.Task, req.Status)
		if err != nil {
			return nil, "", err
		}
		validated, err := validateTodoItems(updated)
		return validated, "", err
	}
	return nil, "", invalidArguments(errors.New("provide markdown checklist or action ('list' or 'clear')"))
}

func applyLegacyAction(current []domaintool.TodoItem, action, taskID, taskDesc, rawStatus string) ([]domaintool.TodoItem, error) {
	items := append([]domaintool.TodoItem(nil), current...)
	id := strings.TrimSpace(taskID)
	desc := strings.TrimSpace(taskDesc)
	status, _ := domaintool.NormalizeTodoStatus(rawStatus)
	if strings.TrimSpace(rawStatus) == "" {
		status = ""
	}
	find := func(target string) int {
		for i, it := range items {
			if strings.EqualFold(strings.TrimSpace(it.ID), target) {
				return i
			}
		}
		return -1
	}
	switch action {
	case "remove":
		idx := find(id)
		if idx < 0 {
			return nil, fmt.Errorf("task %q not found", id)
		}
		return append(items[:idx], items[idx+1:]...), nil
	case "add":
		if desc == "" {
			return nil, errors.New("task description is required")
		}
		if id == "" {
			id = nextTaskID(items)
		}
		if status == "" {
			status = "pending"
		}
		return append(items, domaintool.TodoItem{ID: id, Task: desc, Status: status}), nil
	case "update":
		idx := find(id)
		if idx < 0 {
			return nil, fmt.Errorf("task %q not found", id)
		}
		if status != "" {
			if status == "in_progress" {
				for i := range items {
					if i != idx && items[i].Status == "in_progress" {
						items[i].Status = "pending"
					}
				}
			}
			items[idx].Status = status
		}
		if desc != "" {
			items[idx].Task = desc
		}
		return items, nil
	}
	return nil, invalidArguments(fmt.Errorf("unsupported action %q", action))
}

func nextTaskID(items []domaintool.TodoItem) string {
	used := make(map[string]bool, len(items))
	for _, item := range items {
		used[strings.ToLower(strings.TrimSpace(item.ID))] = true
	}
	for n := len(items) + 1; ; n++ {
		id := fmt.Sprintf("task-%d", n)
		if !used[id] {
			return id
		}
	}
}

func validateTodoItems(items []domaintool.TodoItem) ([]domaintool.TodoItem, error) {
	seenIDs := make(map[string]bool, len(items))
	filtered := make([]domaintool.TodoItem, 0, len(items))
	inProgressCount := 0
	for i, item := range items {
		taskDesc := strings.TrimSpace(item.Task)
		if taskDesc == "" {
			return nil, fmt.Errorf("task at index %d has empty description", i)
		}
		cleanID := domaintool.FirstNonEmpty(strings.TrimSpace(item.ID), fmt.Sprintf("task-%d", len(filtered)+1))
		key := strings.ToLower(cleanID)
		if seenIDs[key] {
			cleanID = nextTaskID(filtered)
			key = strings.ToLower(cleanID)
		}
		seenIDs[key] = true

		status, valid := domaintool.NormalizeTodoStatus(item.Status)
		if !valid {
			return nil, fmt.Errorf("task %q has invalid status %q", cleanID, item.Status)
		}
		if status == "in_progress" {
			inProgressCount++
		}
		filtered = append(filtered, domaintool.TodoItem{ID: cleanID, Task: taskDesc, Status: status})
	}
	if inProgressCount > 1 {
		lastIdx := -1
		for i := len(filtered) - 1; i >= 0; i-- {
			if filtered[i].Status == "in_progress" {
				if lastIdx == -1 {
					lastIdx = i
				} else {
					filtered[i].Status = "pending"
				}
			}
		}
	}
	return filtered, nil
}

func invalidArguments(reason error) error {
	return fmt.Errorf("invalid todo arguments: %v. Use {\"markdown\":\"- [ ] task-1: Describe work\"} or {\"action\":\"list\"}", reason)
}

func formatCounts(items []domaintool.TodoItem) string {
	pending, active, completed := 0, 0, 0
	for _, item := range items {
		switch item.Status {
		case "completed":
			completed++
		case "in_progress":
			active++
		default:
			pending++
		}
	}
	return fmt.Sprintf("Plan updated: %d pending, %d active, %d completed.", pending, active, completed)
}

func formatList(items []domaintool.TodoItem) string {
	if len(items) == 0 {
		return "No active todo plan."
	}
	var sb strings.Builder
	sb.WriteString(formatCounts(items))
	sb.WriteString("\n\n")
	for _, item := range items {
		marker := "[ ]"
		switch item.Status {
		case "completed":
			marker = "[x]"
		case "in_progress":
			marker = "[>]"
		}
		fmt.Fprintf(&sb, "- %s %s: %s\n", marker, item.ID, item.Task)
	}
	return sb.String()
}
