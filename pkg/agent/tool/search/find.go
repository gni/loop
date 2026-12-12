package search

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"loop/pkg/agent/tool/file"
	"loop/pkg/domain/limits"
	domaintool "loop/pkg/domain/tool"
)

type findTool struct{}

// NewFindTool creates a new file finder tool.
func NewFindTool() domaintool.ToolExecutor {
	return &findTool{}
}

func (t *findTool) Name() string { return "find_files" }

func (t *findTool) PromptSnippet() string {
	return domaintool.FormatToolSnippet(t.Name(), "Find files by glob pattern")
}

func (t *findTool) PromptGuidelines() []string {
	return domaintool.FormatToolGuidelines(t.Name(), nil)
}

func (t *findTool) Definition() domaintool.Tool {
	return domaintool.NewFunctionTool(
		"find_files",
		domaintool.FormatToolDescription("find_files", "Find files by glob pattern. Returns up to 500 results (max 2000). Notices report the next unread offset and a lower bound on matching files. Use offset to continue."),
		map[string]domaintool.SchemaProp{
			"pattern": domaintool.StringProp(domaintool.FormatParamDescription("find_files", "pattern", "Glob pattern to match files (e.g. *.py, **/*.json)")),
			"path":    domaintool.StringProp(domaintool.FormatParamDescription("find_files", "path", "Directory to search in (default: current directory)")),
			"limit":   domaintool.NumberProp(domaintool.FormatParamDescription("find_files", "limit", "Maximum results to return (default: 500)")),
			"offset":  domaintool.NumberProp(domaintool.FormatParamDescription("find_files", "offset", file.DefaultLimitTexts["find_param_offset"])),
		},
		"pattern",
	)
}

func (t *findTool) Execute(ctx domaintool.AgentContext, arguments string) (string, error) {
	if err := ctx.Context().Err(); err != nil {
		return "", err
	}
	var args struct {
		Pattern string  `json:"pattern"`
		Glob    string  `json:"glob"`
		Path    string  `json:"path"`
		Dir     string  `json:"dir"`
		Limit   float64 `json:"limit"`
		Offset  float64 `json:"offset"`
	}

	if err := domaintool.ParseToolArguments(arguments, &args, func(p string) { args.Pattern = p }); err != nil {
		return "", err
	}

	pattern := domaintool.FirstNonEmpty(strings.TrimSpace(args.Pattern), strings.TrimSpace(args.Glob), "*")

	searchPath := domaintool.FirstNonEmpty(args.Path, args.Dir, ".")
	safePath, err := ctx.SafePath(searchPath)
	if err != nil {
		return "", err
	}

	if err := validateSearchPath(safePath, ctx.GetWorkspaceRoot()); err != nil {
		return "", err
	}

	info, err := os.Stat(safePath)
	if err != nil {
		return "", fmt.Errorf("cannot access path '%s': %w", searchPath, err)
	}

	limit, err := domaintool.IntegerArgument("limit", args.Limit)
	if err != nil {
		return "", err
	}
	if limit <= 0 || limit > limits.For(ctx).FindMaxResults {
		limit = limits.For(ctx).FindMaxResults
	}

	offset, err := domaintool.IntegerArgument("offset", args.Offset)
	if err != nil {
		return "", err
	}
	if offset < 1 {
		offset = 1
	}

	workspaceRoot := ctx.GetWorkspaceRoot()
	gitIgnore := compileGitIgnore(workspaceRoot, LoadGitIgnore(workspaceRoot))
	globMatcher := compileGlob(pattern)

	var matchedPaths []string
	totalMatches := 0
	limitReached := false

	recordMatch := func(rel string) {
		totalMatches++
		if totalMatches >= offset && len(matchedPaths) < limit {
			matchedPaths = append(matchedPaths, rel)
		}
		if totalMatches >= offset && totalMatches-offset >= limit {
			limitReached = true
		}
	}

	if !info.IsDir() {
		rel := RelSlashPath(workspaceRoot, safePath)
		if globMatcher.Match(rel, filepath.Base(safePath)) {
			recordMatch(rel)
		}
	} else {
		err = filepath.WalkDir(safePath, func(path string, d fs.DirEntry, err error) error {
			if cancelErr := ctx.Context().Err(); cancelErr != nil {
				return cancelErr
			}
			if err != nil {
				if path != safePath && (errors.Is(err, os.ErrPermission) || errors.Is(err, os.ErrNotExist)) {
					if d != nil && d.IsDir() {
						return filepath.SkipDir
					}
					return nil
				}
				return fmt.Errorf("walk search path %s: %w", path, err)
			}
			if path == safePath {
				return nil
			}
			if skip, skipErr := gitIgnore.shouldSkipWalkEntry(path, d); skip {
				return skipErr
			}

			rel := RelSlashPath(workspaceRoot, path)
			relToSearch := RelSlashPath(safePath, path)
			if globMatcher.Match(rel, d.Name()) || (relToSearch != rel && globMatcher.Match(relToSearch, d.Name())) {
				recordMatch(rel)
				if limitReached {
					return fs.SkipAll
				}
			}
			return nil
		})
		if err != nil && err != fs.SkipAll {
			return "", err
		}
	}

	if len(matchedPaths) == 0 {
		if totalMatches > 0 {
			return fmt.Sprintf("No more files at offset %d (%d matches found).", offset, totalMatches), nil
		}
		return fmt.Sprintf("No files found matching pattern '%s' in '%s'\nCheck the parent directory with list_directory, or broaden the filename glob. An empty search does not prove that the intended file should be created.", pattern, searchPath), nil
	}

	cut := file.TruncateHead(matchedPaths, len(matchedPaths), limits.For(ctx).MaxOutputBytes)
	if cut.ShownLines == 0 && len(matchedPaths) > 0 {
		return "", fmt.Errorf("matching path exceeds the output byte budget; narrow the search path or increase max_output_bytes")
	}
	result := cut.Content
	if limitReached || cut.Truncated {
		result += file.SearchLimitNotice("find_files", cut.ShownLines, totalMatches, cut.ShownLines+offset)
	}
	return result, nil
}
