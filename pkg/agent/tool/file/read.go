package file

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/gni/loop/pkg/domain/diagnostic"
	"github.com/gni/loop/pkg/domain/evidence"
	"github.com/gni/loop/pkg/domain/limits"
	"github.com/gni/loop/pkg/domain/message"
	domaintool "github.com/gni/loop/pkg/domain/tool"
	"github.com/gni/loop/pkg/storage"
)

const readDefaultLimit = 2000

type readTool struct{}

func NewReadTool() domaintool.ToolExecutor {
	return &readTool{}
}

func (t *readTool) Name() string { return "read" }

func (t *readTool) Definition() domaintool.Tool {
	return domaintool.NewFunctionTool(
		"read",
		"Read text or image files. Text output follows the configured page budget; use offset and limit to paginate files and saved tool output. Image files (.png, .jpg, .gif, .webp) return visual content blocks.",
		map[string]domaintool.SchemaProp{
			"path":   domaintool.StringProp("Path to a specific file to read (relative or absolute). Do not pass directory paths; use 'list_directory' to inspect directory trees."),
			"offset": domaintool.NumberProp("Line number to start reading from (1-indexed). Optional"),
			"limit":  domaintool.NumberProp("Maximum number of lines to read. Optional"),
		},
		"path",
	)
}

func (t *readTool) Execute(ctx domaintool.AgentContext, arguments string) (string, error) {
	result, err := t.ExecuteResult(ctx, arguments)
	return result.Output, err
}

func safeReadPath(ctx domaintool.AgentContext, path string) (string, error) {
	if reader, ok := ctx.(interface{ SafeReadPath(string) (string, error) }); ok {
		return reader.SafeReadPath(path)
	}
	return ctx.SafePath(path)
}

func (t *readTool) executeRead(ctx domaintool.AgentContext, arguments string, blocks *[]message.ContentBlock, observed *evidence.Record) (string, error) {
	if err := ctx.Context().Err(); err != nil {
		return "", err
	}
	var args struct {
		Path   string  `json:"path"`
		Offset float64 `json:"offset"`
		Limit  float64 `json:"limit"`
	}
	if err := domaintool.ParseToolArguments(arguments, &args, func(path string) { args.Path = path }); err != nil {
		return "", err
	}

	targetPath := ExtractFilePath(arguments, args.Path)
	observed.Target = targetPath
	if targetPath == "" {
		return "", fmt.Errorf("missing required argument: path")
	}

	if args.Offset == 0 || args.Limit == 0 {
		wrapped := ExtractWrappedFloats(arguments, "offset", "limit")
		if args.Offset == 0 {
			args.Offset = wrapped["offset"]
		}
		if args.Limit == 0 {
			args.Limit = wrapped["limit"]
		}
	}

	offset, err := domaintool.IntegerArgument("offset", args.Offset)
	if err != nil {
		return "", err
	}
	limit, err := domaintool.IntegerArgument("limit", args.Limit)
	if err != nil {
		return "", err
	}
	if HasLeakedToolMarkup(targetPath) || strings.ContainsAny(targetPath, "\r\n") {
		return "", &diagnostic.Error{
			Code:   diagnostic.InvalidArguments,
			Target: "read",
			Cause:  fmt.Errorf("invalid path: argument contains embedded newlines or raw tool-call markup; pass a single clean file path"),
		}
	}
	if strings.ContainsAny(targetPath, "*?") {
		displayPath := SanitizeErrorPathSnippet(targetPath, 120)
		return "", fmt.Errorf("path '%s' contains glob wildcards. The 'read' tool requires a specific file path; use the 'find_files' tool instead to search files matching this pattern (e.g. find_files(pattern: '%s'))", displayPath, displayPath)
	}

	safePath, info, err := resolveReadTarget(ctx, targetPath)
	observed.Target = safePath
	if err != nil {
		return "", err
	}
	workspaceRoot := ctx.GetWorkspaceRoot()
	if info.IsDir() {
		return "", fmt.Errorf("path '%s' is a directory; use list_directory", targetPath)
	}
	unlock, err := LockPathContext(ctx.Context(), safePath)
	if err != nil {
		return "", err
	}
	defer unlock()

	bounds := limits.For(ctx)
	offset = max(1, offset)
	if limit == 0 {
		limit = readDefaultLimit
	}
	limit = min(limit, bounds.MaxOutputLines)
	budget := limits.ToolOutputBytes(ctx)
	if relative, err := filepath.Rel(workspaceRoot, safePath); err == nil && storage.IsSpillPath(relative) {
		return readSpillPage(ctx.Context(), workspaceRoot, relative, "", offset, limit, budget, bounds.ReadMaxLineLength)
	}
	maxReadBytes := bounds.MaxReadFileBytes
	if info.Size() > int64(maxReadBytes) {
		return "", fmt.Errorf("file size (%d bytes) is too large; maximum allowed size is %d bytes", info.Size(), maxReadBytes)
	}

	if err := ctx.Context().Err(); err != nil {
		return "", err
	}
	data, err := storage.ReadFileContext(ctx.Context(), safePath, int64(maxReadBytes))
	if err != nil {
		return "", fmt.Errorf("failed to read file: %w", err)
	}
	observed.Revision = fmt.Sprintf("%x", sha256.Sum256(data))

	recordFullRead := func() {
		if observer, ok := ctx.(domaintool.FileObserver); ok {
			observer.RecordRead(safePath, data)
		}
	}

	mime := http.DetectContentType(data)
	switch mime {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		block, err := message.AttachmentFromBytes(data)
		if err != nil {
			return "", err
		}
		*blocks = []message.ContentBlock{block}
		recordFullRead()
		return fmt.Sprintf("Read image file %s [%s, %d bytes]", targetPath, mime, len(data)), nil
	}
	if IsBinary(data) {
		return "", fmt.Errorf("cannot read binary file; the read tool only supports text files and images")
	}

	_, textWithoutBOM := SplitBOM(data)
	contentStr := SanitizeUTF8([]byte(textWithoutBOM))
	if len(data) == 0 || strings.TrimSpace(contentStr) == "" {
		text, err := renderReadPage("", []string{"(empty file)"}, offset, 1, budget)
		if err == nil {
			recordFullRead()
		}
		return text, err
	}

	lines := strings.Split(contentStr, "\n")
	if offset > len(lines) {
		return "", fmt.Errorf("offset %d is beyond end of file (%d lines total)", offset, len(lines))
	}
	end := min(len(lines), offset+limit-1)
	window := make([]string, 0, end-offset+1)
	for _, line := range lines[offset-1 : end] {
		window = append(window, TruncateLine(line, bounds.ReadMaxLineLength))
	}
	text, shownEnd, clipped, err := renderReadPageCoverage("", window, offset, len(lines), budget)
	if err != nil {
		return "", err
	}
	complete := !clipped
	for i := offset; i <= shownEnd; i++ {
		if window[i-offset] != strings.TrimSuffix(lines[i-1], "\r") {
			complete = false
			break
		}
	}
	if coverage, ok := ctx.(interface {
		RecordReadRange(string, []byte, int, int, bool)
	}); ok {
		coverage.RecordReadRange(safePath, data, offset, shownEnd, complete)
	} else if offset == 1 && shownEnd == len(lines) && complete {
		recordFullRead()
	}
	return text, nil
}
