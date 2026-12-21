package tool

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	filetool "github.com/gni/loop/pkg/agent/tool/file"
	"github.com/gni/loop/pkg/domain/diagnostic"
)

func RecoveryFor(name, arguments string, err error) *diagnostic.Recovery {
	if err == nil || errors.Is(err, context.Canceled) {
		return nil
	}
	var failure *diagnostic.Error
	target := filetool.ExtractFilePath(arguments)
	code := diagnostic.Code("")
	line := 0
	if errors.As(err, &failure) {
		code, line = failure.Code, failure.Line
		if failure.Target != "" {
			target = failure.Target
		}
	} else if errors.Is(err, os.ErrNotExist) {
		code = diagnostic.MissingPath
	} else if errors.Is(err, os.ErrPermission) {
		code = diagnostic.PermissionDenied
	}
	if errors.Is(err, context.DeadlineExceeded) && code != diagnostic.CommandFailed {
		return nil
	}
	recovery := &diagnostic.Recovery{Code: code}
	var next map[string]any
	switch code {
	case diagnostic.ReadRequired, diagnostic.RevisionChanged:
		recovery.Instruction = "Read the current file before editing."
		recovery.Tool, next = "read", map[string]any{"path": target}
	case diagnostic.EditNotFound:
		recovery.Instruction = "Not applied; re-read target lines and copy exact unique oldText."
		recovery.Tool, next = "read", map[string]any{"path": target}
		if line > 0 {
			next["offset"], next["limit"] = max(1, line-5), 40
		}
	case diagnostic.AmbiguousEdit:
		recovery.Instruction = "Not applied; add surrounding lines to make oldText unique."
		recovery.Tool, next = "read", map[string]any{"path": target}
	case diagnostic.MissingPath:
		recovery.Instruction = "Path not found; locate it before retrying."
		if target != "" && !filetool.HasLeakedToolMarkup(target) && !strings.ContainsAny(target, "\r\n\"'{}[]") {
			recovery.Tool, next = "find_files", map[string]any{"pattern": filepath.Base(target), "limit": 20}
		}
	case diagnostic.PermissionDenied:
		recovery.Instruction = "Permission denied; report instead of retrying."
	case diagnostic.SyntaxInvalid:
		recovery.Instruction = "Not saved; fix the syntax error before retrying."
	case diagnostic.InvalidArguments:
		recovery.Instruction = "Fix argument names/types to match the tool schema."
	case diagnostic.CommandFailed:
		recovery.Instruction = "Inspect the exit code and output, fix the cause, then re-run."
		if errors.Is(err, context.DeadlineExceeded) {
			recovery.Instruction = "Timed out; inspect state/output before retrying with a narrower command or timeout."
		}
	default:
		return nil
	}
	if target == "" && recovery.Tool == "read" {
		recovery.Tool, next = "", nil
	}
	if next != nil {
		recovery.Arguments, _ = json.Marshal(next)
	}
	return recovery
}
