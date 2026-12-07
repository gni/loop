package search

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"loop/pkg/agent/tool/file"
	"loop/pkg/domain/diagnostic"
	"loop/pkg/domain/limits"
	domaintool "loop/pkg/domain/tool"
)

type listTool struct{}

func NewListTool() domaintool.ToolExecutor {
	return &listTool{}
}

func (t *listTool) Name() string { return "list_directory" }

func (t *listTool) PromptSnippet() string {
	return domaintool.FormatToolSnippet(t.Name(), "List directory contents")
}

func (t *listTool) PromptGuidelines() []string {
	return domaintool.FormatToolGuidelines(t.Name(), []string{
		"Use 'list_directory' to inspect directories. Use 'find_files' or 'grep' to search recursively across subdirectories.",
	})
}

func (t *listTool) Definition() domaintool.Tool {
	return domaintool.NewFunctionTool(
		"list_directory",
		domaintool.FormatToolDescription("list_directory", "List directory contents. Lists up to 150 entries (max 1000) at up to depth 3 (max 8). Notices state the exact next offset and the total entry count, so use offset to continue."),
		map[string]domaintool.SchemaProp{
			"path":   domaintool.StringProp(domaintool.FormatParamDescription("list_directory", "path", "Directory to list (default: current directory)")),
			"depth":  domaintool.NumberProp(domaintool.FormatParamDescription("list_directory", "depth", "Depth to list (1 for flat, 2+ for recursive, default: 1)")),
			"offset": domaintool.NumberProp(domaintool.FormatParamDescription("list_directory", "offset", file.DefaultLimitTexts["list_param_offset"])),
		},
	)
}

func (t *listTool) Execute(ctx domaintool.AgentContext, arguments string) (string, error) {
	if err := ctx.Context().Err(); err != nil {
		return "", err
	}
	var args struct {
		Path    string  `json:"path"`
		Dir     string  `json:"dir"`
		DirPath string  `json:"dir_path"`
		Depth   float64 `json:"depth"`
		Offset  float64 `json:"offset"`
	}

	if trimmed := strings.TrimSpace(arguments); trimmed != "" && trimmed != "{}" {
		if err := domaintool.ParseToolArguments(arguments, &args, func(s string) { args.Path = s }); err != nil {
			return "", err
		}
	}

	targetPath := domaintool.FirstNonEmpty(args.Path, args.Dir, args.DirPath, ".")
	if cleaned, leaked := file.SanitizeLeakedToolPath(targetPath); leaked {
		if cleaned == "" {
			return "", &diagnostic.Error{
				Code:   diagnostic.InvalidArguments,
				Target: "list_directory",
				Cause:  fmt.Errorf("invalid path: argument contained raw tool-call markup; pass a single clean directory path"),
			}
		}
		targetPath = cleaned
	}
	if file.HasLeakedToolMarkup(targetPath) || strings.ContainsAny(targetPath, "\r\n") {
		return "", &diagnostic.Error{
			Code:   diagnostic.InvalidArguments,
			Target: "list_directory",
			Cause:  fmt.Errorf("invalid path: argument contains embedded newlines or raw tool-call markup; pass a single clean directory path"),
		}
	}

	depth, err := domaintool.IntegerArgument("depth", args.Depth)
	if err != nil {
		return "", err
	}
	if depth <= 0 {
		depth = 1
	} else if depth > limits.For(ctx).ListMaxDepth {
		depth = limits.For(ctx).ListMaxDepth
	}

	offset, err := domaintool.IntegerArgument("offset", args.Offset)
	if err != nil {
		return "", err
	}
	if offset < 1 {
		offset = 1
	}

	safePath, err := ctx.SafePath(targetPath)
	if err != nil {
		return "", err
	}

	if err := validateSearchPath(safePath, ctx.GetWorkspaceRoot()); err != nil {
		return "", err
	}
	if strings.ContainsAny(targetPath, "*?") {
		displayPath := file.SanitizeErrorPathSnippet(targetPath, 120)
		return "", fmt.Errorf("path '%s' contains glob wildcards. The 'list_directory' tool only accepts directory paths; use the 'find_files' tool instead to search files by glob pattern (e.g. find_files(pattern: '%s'))", displayPath, displayPath)
	}

	info, err := os.Stat(safePath)
	if err != nil {
		return "", fmt.Errorf("cannot access path '%s': %w", targetPath, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("path '%s' is a file, not a directory. Use the 'read' tool to view its contents", targetPath)
	}

	bounds := limits.For(ctx)
	return listDirectoryTreeWithLimits(ctx.Context(), safePath, ctx.GetWorkspaceRoot(), depth, bounds.ListMaxEntries, offset, bounds)
}

func ListDirectoryTreeContext(ctx context.Context, dirPath, workspaceRoot string, maxDepth, maxEntries, offset int) (string, error) {
	return listDirectoryTreeWithLimits(ctx, dirPath, workspaceRoot, maxDepth, maxEntries, offset, limits.Current())
}

func listDirectoryTreeWithLimits(ctx context.Context, dirPath, workspaceRoot string, maxDepth, maxEntries, offset int, bounds limits.Limits) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := validateSearchPath(dirPath, workspaceRoot); err != nil {
		return "", err
	}
	if maxDepth <= 0 {
		maxDepth = 2
	}
	if maxDepth > bounds.ListMaxDepth {
		maxDepth = bounds.ListMaxDepth
	}
	if maxEntries <= 0 || maxEntries > bounds.ListMaxEntries {
		maxEntries = bounds.ListMaxEntries
	}
	if offset < 1 {
		offset = 1
	}

	gitIgnorePatterns := LoadGitIgnore(workspaceRoot)

	relBase, err := filepath.Rel(workspaceRoot, dirPath)
	var header string
	if err != nil || relBase == "." || relBase == "" {
		header = "./\n"
	} else {
		header = filepath.ToSlash(relBase) + "/\n"
	}

	rendered := []string{strings.TrimRight(header, "\n")}

	shown := 0
	total := 0
	bytesUsed := 0
	limitReached := false
	bytesReached := false

	var walkErr error
	var walkTree func(currentDir string, prefix string, depth int)
	walkTree = func(currentDir string, prefix string, depth int) {
		if walkErr = ctx.Err(); walkErr != nil {
			return
		}
		if depth > maxDepth {
			return
		}

		entries, err := os.ReadDir(currentDir)
		if err != nil {
			if depth > 1 && (errors.Is(err, os.ErrPermission) || errors.Is(err, os.ErrNotExist)) {
				return
			}
			walkErr = fmt.Errorf("read directory %s: %w", currentDir, err)
			return
		}

		var validEntries []os.DirEntry
		for _, entry := range entries {
			if walkErr = ctx.Err(); walkErr != nil {
				return
			}
			name := entry.Name()
			fullPath := filepath.Join(currentDir, name)

			if entry.IsDir() {
				if IsIgnoredDirName(name) || IsIgnoredByGitEntry(fullPath, workspaceRoot, gitIgnorePatterns, true) {
					continue
				}
			} else {
				if IsIgnoredFileName(name) || IsIgnoredByGitEntry(fullPath, workspaceRoot, gitIgnorePatterns, false) {
					continue
				}
			}
			validEntries = append(validEntries, entry)
		}

		sort.Slice(validEntries, func(i, j int) bool {
			if validEntries[i].IsDir() != validEntries[j].IsDir() {
				return validEntries[i].IsDir()
			}
			return strings.ToLower(validEntries[i].Name()) < strings.ToLower(validEntries[j].Name())
		})

		for i, entry := range validEntries {
			if walkErr = ctx.Err(); walkErr != nil {
				return
			}
			total++

			isLast := i == len(validEntries)-1
			connector := "├── "
			childPrefix := prefix + "│   "
			if isLast {
				connector = "└── "
				childPrefix = prefix + "    "
			}

			name := entry.Name()
			line := prefix + connector + name
			if entry.IsDir() {
				line += "/"
			}

			if total >= offset && !limitReached && !bytesReached {
				if shown >= maxEntries {
					limitReached = true
				} else if bytesUsed+len(line)+1 > bounds.MaxOutputBytes {
					bytesReached = true
				} else {
					bytesUsed += len(line) + 1
					rendered = append(rendered, line)
					shown++
				}
			}

			if entry.IsDir() {
				walkTree(filepath.Join(currentDir, name), childPrefix, depth+1)
				if walkErr != nil {
					return
				}
			}
		}
	}

	walkTree(dirPath, "", 1)
	if walkErr != nil {
		return "", walkErr
	}
	if shown == 0 && bytesReached {
		return "", fmt.Errorf("directory entry exceeds the output byte budget; increase max_output_bytes before retrying")
	}

	if limitReached || bytesReached {
		next := shown + offset
		notice := file.SearchLimitNotice("list_directory", shown, total, next)
		if bytesReached && !limitReached {
			notice = file.OutputLimitNotice("list_directory", bounds.MaxOutputBytes/1024, shown, total, next)
		}
		rendered = append(rendered, strings.TrimRight(notice, "\n"))
	}

	return strings.Join(rendered, "\n"), nil
}
