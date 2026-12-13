package tool

import (
	"loop/pkg/agent/tool/bash"
	filetool "loop/pkg/agent/tool/file"
	"loop/pkg/agent/tool/search"
	"loop/pkg/agent/tool/todo"
	"loop/pkg/domain/observation"
	domaintool "loop/pkg/domain/tool"
)

type (
	FileObservationTracker = observation.FileObservationTracker
	FileObserver           = domaintool.FileObserver
	TodoItem               = domaintool.TodoItem
	TodoState              = domaintool.TodoState
)

var NewFileObservationTracker = observation.NewFileObservationTracker

func NormalizeName(name string) string { return domaintool.NormalizeName(name) }
func SanitizeUTF8(data []byte) string  { return filetool.SanitizeUTF8(data) }

func NewBashTool() ToolExecutor  { return bash.NewBashTool() }
func NewReadTool() ToolExecutor  { return filetool.NewReadTool() }
func NewWriteTool() ToolExecutor { return filetool.NewWriteTool() }
func NewEditTool() ToolExecutor  { return filetool.NewEditTool() }
func NewFindTool() ToolExecutor  { return search.NewFindTool() }
func NewGrepTool() ToolExecutor  { return search.NewGrepTool() }
func NewListTool() ToolExecutor  { return search.NewListTool() }
func NewTodoTool() ToolExecutor  { return todo.NewTodoTool() }
