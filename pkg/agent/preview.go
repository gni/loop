package agent

import (
	"os"
	"strings"

	filetool "github.com/gni/loop/pkg/agent/tool/file"
	domaintool "github.com/gni/loop/pkg/domain/tool"
	"github.com/gni/loop/pkg/storage"
)

func PreviewToolDiff(a *Agent, toolName, arguments string) string {
	if a == nil {
		return ""
	}
	ctx := a.Context()
	if ctx.Err() != nil {
		return ""
	}
	maxBytes := a.GetLimits().MaxReadFileBytes
	// JSON escaping can expand a file body; bound argument parsing as well.
	if len(arguments) > maxBytes*8 {
		return ""
	}
	norm := domaintool.NormalizeName(toolName)
	if norm != "write" && norm != "edit" {
		return ""
	}
	var targetPath, newContent string
	var edits []filetool.ReplaceEdit
	var err error
	if norm == "edit" {
		targetPath, edits, err = filetool.ParseEditArguments(arguments)
	} else {
		targetPath, newContent, err = filetool.ParseWriteArguments(arguments)
	}
	if err != nil || targetPath == "" {
		return ""
	}
	safePath, err := a.SafePath(targetPath)
	if err != nil {
		return ""
	}

	unlock, err := filetool.LockPathContext(ctx, safePath)
	if err != nil {
		return ""
	}
	existingBytes, readErr := storage.ReadFileContext(ctx, safePath, int64(maxBytes))
	unlock()
	if ctx.Err() != nil || (readErr != nil && !os.IsNotExist(readErr)) || filetool.IsBinary(existingBytes) {
		return ""
	}
	oldContent, rawContent := "", ""
	if readErr == nil {
		_, rawStr := filetool.SplitBOM(existingBytes)
		rawContent = rawStr
		oldContent = strings.ReplaceAll(rawStr, "\r\n", "\n")
	}

	if norm == "write" {
		if len(newContent) > maxBytes || len(filetool.DetectOmissionPlaceholders(newContent)) > 0 {
			return ""
		}
		diff, _ := filetool.GenerateDisplayDiffContext(ctx, oldContent, strings.ReplaceAll(newContent, "\r\n", "\n"), 3)
		return diff
	}

	if readErr != nil {
		return ""
	}
	for _, edit := range edits {
		if edit.Path == "" {
			continue
		}
		path, err := a.SafePath(edit.Path)
		if err != nil || path != safePath {
			return ""
		}
	}
	previewContent, err := filetool.ApplyEdits(ctx, rawContent, edits, maxBytes)
	if err != nil || previewContent == rawContent {
		return ""
	}
	// The planner retains line endings; execution also restores the BOM.
	finalSize := len(previewContent)
	if hasBOM, _ := filetool.SplitBOM(existingBytes); hasBOM {
		finalSize += 3
	}
	if finalSize > maxBytes {
		return ""
	}
	diff, _ := filetool.GenerateDisplayDiffContext(ctx, oldContent, strings.ReplaceAll(previewContent, "\r\n", "\n"), 3)
	return diff
}
