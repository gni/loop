package agent

import (
	"context"

	"github.com/gni/loop/pkg/agent/run"
	domaintool "github.com/gni/loop/pkg/domain/tool"
)

func currentTaskPlan(ctx context.Context, fallback func() []domaintool.TodoItem) []domaintool.TodoItem {
	if current := run.TaskSnapshot(ctx); current != nil {
		items := make([]domaintool.TodoItem, len(current.Plan))
		for i, item := range current.Plan {
			items[i] = domaintool.TodoItem{ID: item.ID, Task: item.Description, Status: item.Status}
		}
		return items
	}
	return fallback()
}

func (a *Agent) GetTodos() []domaintool.TodoItem {
	if a == nil {
		return nil
	}
	a.TodosMu.RLock()
	defer a.TodosMu.RUnlock()
	res := make([]domaintool.TodoItem, len(a.Todos))
	copy(res, a.Todos)
	return res
}

func (a *Agent) SetTodos(todos []domaintool.TodoItem) error {
	if a == nil {
		return nil
	}
	a.TodosMu.Lock()
	a.Todos = make([]domaintool.TodoItem, len(todos))
	copy(a.Todos, todos)
	a.TodosMu.Unlock()
	a.RefreshPlanStatus()
	return nil
}

// RefreshPlanStatus synchronizes a newly attached UI with restored task state.
func (a *Agent) RefreshPlanStatus() {
	if a == nil || a.UI == nil {
		return
	}
	todos := a.GetTodos()
	completed := 0
	for _, item := range todos {
		if item.Status == "completed" {
			completed++
		}
	}
	a.UI.UpdatePlanStatus(completed, len(todos))
}
