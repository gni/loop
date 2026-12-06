package tool

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"loop/pkg/agent/run"
	"loop/pkg/agent/tool/file"
	"loop/pkg/domain/evidence"
	domaintool "loop/pkg/domain/tool"
)

var errTaskIDMissing = errors.New("missing required argument: task_id")

func taskIDString(v any) (string, error) {
	switch value := v.(type) {
	case nil:
		return "", nil
	case string:
		return strings.TrimSpace(value), nil
	case float64:
		number, err := domaintool.IntegerArgument("task_id", value)
		if err != nil {
			return "", err
		}
		return strconv.Itoa(number), nil
	case int:
		if value >= 0 {
			return strconv.Itoa(value), nil
		}
	case int64:
		if value >= 0 {
			return strconv.FormatInt(value, 10), nil
		}
	}
	return "", fmt.Errorf("task_id must be a string or a nonnegative integer")
}

func parseTaskID(arguments string) (string, error) {
	var raw string
	var args struct {
		TaskID    any `json:"task_id"`
		TaskIDAlt any `json:"taskId"`
		ID        any `json:"id"`
		Task      any `json:"task"`
	}
	if err := ParseToolArguments(arguments, &args, func(s string) { raw = s }); err != nil {
		return "", err
	}
	var id string
	for _, value := range []any{raw, args.TaskID, args.TaskIDAlt, args.ID, args.Task} {
		candidate, err := taskIDString(value)
		if err != nil {
			return "", err
		}
		if candidate == "" {
			continue
		}
		if id != "" && candidate != id {
			return "", fmt.Errorf("conflicting task IDs")
		}
		id = candidate
	}
	if id == "" {
		return "", errTaskIDMissing
	}
	return id, nil
}

type taskStatusRequest struct {
	ids          []string
	explicitList bool
	full         bool
	waitSeconds  float64
	waitAll      bool
}

func parseTaskStatusRequest(arguments string) (taskStatusRequest, error) {
	var req taskStatusRequest
	trimmed := strings.TrimSpace(arguments)
	if trimmed == "" || trimmed == "{}" {
		return req, nil
	}

	var raw string
	var args struct {
		TaskID      any     `json:"task_id"`
		TaskIDAlt   any     `json:"taskId"`
		ID          any     `json:"id"`
		Task        any     `json:"task"`
		TaskIDs     []any   `json:"task_ids"`
		IDs         []any   `json:"ids"`
		Tasks       []any   `json:"tasks"`
		Full        bool    `json:"full"`
		WaitSeconds float64 `json:"wait_seconds"`
		Wait        float64 `json:"wait"`
		Timeout     float64 `json:"timeout"`
		WaitAll     bool    `json:"wait_all"`
	}
	if err := ParseToolArguments(arguments, &args, func(s string) { raw = s }); err != nil {
		return req, err
	}

	req.full = args.Full
	req.waitAll = args.WaitAll
	waitSecs := args.WaitSeconds
	if waitSecs == 0 {
		waitSecs = args.Wait
	}
	if waitSecs == 0 {
		waitSecs = args.Timeout
	}
	if math.IsNaN(waitSecs) || math.IsInf(waitSecs, 0) || waitSecs < 0 {
		return req, fmt.Errorf("wait_seconds must be a nonnegative number")
	}
	if waitSecs > 60 {
		waitSecs = 60
	}
	req.waitSeconds = waitSecs

	var singleID string
	for _, value := range []any{raw, args.TaskID, args.TaskIDAlt, args.ID, args.Task} {
		candidate, err := taskIDString(value)
		if err != nil {
			return req, err
		}
		if candidate == "" {
			continue
		}
		if singleID != "" && candidate != singleID {
			return req, fmt.Errorf("conflicting task IDs")
		}
		singleID = candidate
	}

	seen := make(map[string]bool)
	addID := func(id string) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		req.ids = append(req.ids, id)
	}
	if singleID != "" {
		addID(singleID)
	}

	for _, list := range [][]any{args.TaskIDs, args.IDs, args.Tasks} {
		if len(list) > 0 {
			req.explicitList = true
		}
		for _, item := range list {
			candidate, err := taskIDString(item)
			if err != nil {
				return req, err
			}
			addID(candidate)
		}
	}
	return req, nil
}

func resolveTaskIDArg(ctx AgentContext, arguments, missingKey, missingFallback string) (string, error) {
	taskID, err := parseTaskID(arguments)
	if err != nil {
		if errors.Is(err, errTaskIDMissing) {
			return "", errors.New(RuntimeMessage(missingKey, missingFallback))
		}
		return "", err
	}
	if r, ok := ctx.(interface{ ResolveTaskID(string) string }); ok {
		taskID = r.ResolveTaskID(taskID)
	}
	return taskID, nil
}

type taskStatusTool struct{}

func NewTaskStatusTool() ToolExecutor {
	return &taskStatusTool{}
}

func (t *taskStatusTool) Name() string { return "get_task_status" }

func (t *taskStatusTool) PromptSnippet() string {
	return FormatToolSnippet(t.Name(), "Check or wait on one, multiple, or all background tasks and read their output")
}

func (t *taskStatusTool) Definition() Tool {
	return NewFunctionTool(
		"get_task_status",
		FormatToolDescription("get_task_status", "Retrieve background command status and new stdout/stderr since the previous poll. Pass task_id for one task, task_ids for multiple tasks, or omit both to inspect all tasks. Set wait_seconds (up to 60) to wait for completion or new output; set wait_all=true to wait for all targeted tasks to finish. Use full=true to reread the complete buffer."),
		map[string]SchemaProp{
			"task_id":      StringProp(FormatParamDescription("get_task_status", "task_id", "ID of a single background task (e.g. 'go-test-pkg-ui'). Optional when task_ids is provided or omitted to inspect all tasks.")),
			"task_ids":     {Type: "array", Description: FormatParamDescription("get_task_status", "task_ids", "Optional list of background task IDs to inspect or wait on together."), Items: &SchemaProp{Type: "string"}},
			"full":         {Type: "boolean", Description: FormatParamDescription("get_task_status", "full", "Return the full buffered output instead of only new output.")},
			"wait_seconds": NumberProp(FormatParamDescription("get_task_status", "wait_seconds", "Optional seconds (up to 60) to wait for completion or new output before returning.")),
			"wait_all":     {Type: "boolean", Description: FormatParamDescription("get_task_status", "wait_all", "When waiting on tasks, wait until all targeted tasks finish instead of waking on the first update.")},
		},
	)
}

func (t *taskStatusTool) Execute(ctx AgentContext, arguments string) (string, error) {
	result, err := t.ExecuteResult(ctx, arguments)
	return result.Output, err
}

func readSingleTaskStatus(ctx AgentContext, taskID string, full bool) (ToolResult, error) {
	result := ToolResult{}
	var status, output, cmdStr string
	var err error
	var snapshot *domaintool.BackgroundTaskSnapshot
	if provider, ok := ctx.(domaintool.TaskOutputSnapshotProvider); ok {
		snapshot, output, err = run.ReadBackgroundTaskOutput(ctx.Context(), taskID, full, provider)
	}
	if snapshot != nil && err == nil {
		status, cmdStr, result.Evidence = snapshot.Status, snapshot.Command, snapshot.Evidence
	} else if err == nil {
		readStatus := ctx.GetTaskStatus
		if full {
			if fullProvider, ok := ctx.(domaintool.FullTaskStatusProvider); ok {
				readStatus = fullProvider.GetFullTaskStatus
			}
		}
		status, output, err = readStatus(taskID)
		if err == nil {
			fullOutput := output
			if versioned, ok := ctx.(domaintool.TaskOutputVersionProvider); ok {
				output = run.NewBackgroundOutput(ctx.Context(), taskID, output, versioned.GetTaskOutputVersion(taskID))
			} else {
				output = run.NewBackgroundOutput(ctx.Context(), taskID, output)
			}
			if full {
				output = fullOutput
			}
			if provider, ok := ctx.(interface{ GetTaskEvidence(string) *evidence.Record }); ok {
				result.Evidence = provider.GetTaskEvidence(taskID)
			}
			if provider, ok := ctx.(domaintool.TaskCommandProvider); ok {
				cmdStr = provider.GetTaskCommand(taskID)
			}
		}
	}
	if err != nil {
		result.IsError = true
		return result, fmt.Errorf("get status for task %q: %w", taskID, err)
	}
	if cmdStr != "" {
		displayCmd := strings.TrimSpace(cmdStr)
		if idx := strings.Index(displayCmd, "\n"); idx != -1 {
			displayCmd = strings.TrimSpace(displayCmd[:idx])
		}
		if len(displayCmd) > 50 {
			displayCmd = file.UTF8SafePrefix(displayCmd, 47) + "..."
		}
		result.Output = RuntimeMessagef("task_status_cmd_output", "Task %s (%s) is currently: %s\n\nOutput:\n%s", taskID, displayCmd, status, output)
	} else {
		result.Output = RuntimeMessagef("task_status_output", "Task %s is currently: %s\n\nOutput:\n%s", taskID, status, output)
	}
	return result, nil
}

func (t *taskStatusTool) ExecuteResult(ctx AgentContext, arguments string) (ToolResult, error) {
	result := ToolResult{}
	if err := ctx.Context().Err(); err != nil {
		result.IsError = true
		return result, err
	}
	req, err := parseTaskStatusRequest(arguments)
	if err != nil {
		result.IsError = true
		return result, err
	}

	targetIDs := req.ids
	if len(targetIDs) > 0 {
		if r, ok := ctx.(interface{ ResolveTaskID(string) string }); ok {
			resolved := make([]string, 0, len(targetIDs))
			seen := make(map[string]bool, len(targetIDs))
			for _, id := range targetIDs {
				rid := r.ResolveTaskID(id)
				if rid != "" && !seen[rid] {
					seen[rid] = true
					resolved = append(resolved, rid)
				}
			}
			targetIDs = resolved
		}
	} else {
		if lister, ok := ctx.(domaintool.TaskIDsLister); ok {
			targetIDs = lister.ListTaskIDs()
			if len(targetIDs) == 0 {
				result.Output = "No background tasks registered."
				return result, nil
			}
		} else {
			result.IsError = true
			return result, errors.New(RuntimeMessage("task_missing_arg_status", "missing required argument 'task_id'. Provide the ID of the background task (e.g. 'go-test-pkg-ui')."))
		}
	}

	if req.waitSeconds > 0 {
		if waiter, ok := ctx.(domaintool.TaskWaiter); ok {
			waitDur := time.Duration(req.waitSeconds * float64(time.Second))
			if waitDur <= 0 {
				waitDur = time.Millisecond
			}
			if err := waiter.WaitForTasks(ctx.Context(), targetIDs, req.waitAll, waitDur); err != nil {
				result.IsError = true
				return result, err
			}
		}
	}

	if len(targetIDs) == 1 && !req.explicitList {
		return readSingleTaskStatus(ctx, targetIDs[0], req.full)
	}

	sections := make([]string, 0, len(targetIDs))
	var firstErr error
	errCount := 0
	var lastResult ToolResult
	for _, id := range targetIDs {
		one, oneErr := readSingleTaskStatus(ctx, id, req.full)
		if oneErr != nil {
			errCount++
			if firstErr == nil {
				firstErr = oneErr
			}
			sections = append(sections, fmt.Sprintf("Task %s error: %v", id, oneErr))
			continue
		}
		lastResult = one
		sections = append(sections, one.Output)
	}
	if errCount == len(targetIDs) && firstErr != nil {
		result.IsError = true
		return result, firstErr
	}
	if len(targetIDs) == 1 && errCount == 0 {
		return lastResult, nil
	}
	result.Output = strings.Join(sections, "\n\n---\n\n")
	return result, nil
}

type taskKillTool struct{}

func NewTaskKillTool() ToolExecutor {
	return &taskKillTool{}
}

func (t *taskKillTool) Name() string { return "stop_task" }

func (t *taskKillTool) PromptSnippet() string {
	return FormatToolSnippet(t.Name(), "Terminate a running background task")
}

func (t *taskKillTool) Definition() Tool {
	return NewFunctionTool(
		"stop_task",
		FormatToolDescription("stop_task", "Terminate a running background task."),
		map[string]SchemaProp{
			"task_id": StringProp(FormatParamDescription("stop_task", "task_id", "The ID of the task to terminate.")),
		},
		"task_id",
	)
}

func (t *taskKillTool) Execute(ctx AgentContext, arguments string) (string, error) {
	taskID, err := resolveTaskIDArg(ctx, arguments, "task_missing_arg_kill", "missing required argument 'task_id'. Provide the ID of the background task to kill (e.g. 'go-test-pkg-ui').")
	if err != nil {
		return "", err
	}

	if err := ctx.KillTask(taskID); err != nil {
		return "", fmt.Errorf(RuntimeMessage("task_kill_failed", "failed to terminate task %q: %w"), taskID, err)
	}

	return RuntimeMessagef("task_kill_success", "Task %s successfully terminated.", taskID), nil
}
