package search

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"loop/pkg/agent/tool/file"
	"loop/pkg/domain/limits"
	domaintool "loop/pkg/domain/tool"
	"loop/pkg/storage"
)

type grepArgs struct {
	Pattern            string  `json:"pattern"`
	Query              string  `json:"query"`
	Q                  string  `json:"q"`
	Path               string  `json:"path"`
	SearchPath         string  `json:"search_path"`
	Glob               string  `json:"glob"`
	IgnoreCase         bool    `json:"ignore_case"`
	IgnoreCaseCamel    bool    `json:"ignoreCase"`
	CaseInsensitive    bool    `json:"case_insensitive"`
	CaseSensitive      *bool   `json:"case_sensitive"`
	CaseSensitiveCamel *bool   `json:"caseSensitive"`
	Literal            bool    `json:"literal"`
	Context            float64 `json:"context"`
	Limit              float64 `json:"limit"`
	Offset             float64 `json:"offset"`
}

func NewGrepTool() domaintool.ToolExecutor {
	return domaintool.FuncTool[grepArgs]{
		Def: domaintool.NewFunctionTool(
			"grep",
			"Search file contents for regex or literal strings across the workspace.",
			map[string]domaintool.SchemaProp{
				"pattern":     domaintool.StringProp("Regular expression pattern to search for (or literal string)."),
				"path":        domaintool.StringProp("Directory or file to search in (default: current directory)."),
				"glob":        domaintool.StringProp("Optional file glob pattern to filter files by name (e.g. '*.go')."),
				"ignore_case": domaintool.BoolProp("Case-insensitive search (default: false)."),
				"literal":     domaintool.BoolProp("Treat pattern as a literal string instead of regex (default: false)."),
				"context":     domaintool.NumberProp("Lines of context around each match (default: 0)."),
				"limit":       domaintool.NumberProp("Maximum matching lines to return (default: 100, max: 500)."),
				"offset":      domaintool.NumberProp("Match offset (1-indexed)."),
			},
		),
		Fallback: func(a *grepArgs, p string) { a.Pattern = p },
		Run:      runGrep,
	}
}

var utf8BOMBytes = []byte{0xEF, 0xBB, 0xBF}

func foldASCIIByte(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

func containsASCIIFold[S ~string | ~[]byte](haystack S, lowerNeedle string) bool {
	n := len(lowerNeedle)
	if n == 0 {
		return true
	}
	if n > len(haystack) {
		return false
	}
	first := lowerNeedle[0]
	limit := len(haystack) - n
	for i := 0; i <= limit; i++ {
		if foldASCIIByte(haystack[i]) != first {
			continue
		}
		j := 1
		for j < n && foldASCIIByte(haystack[i+j]) == lowerNeedle[j] {
			j++
		}
		if j == n {
			return true
		}
	}
	return false
}

func isASCII[S ~string | ~[]byte](data S) bool {
	for i := range len(data) {
		if data[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func buildLineMatcher(pattern string, literal, ignoreCase bool) (func(string) bool, func([]byte) bool, error) {
	if pattern == "" {
		return nil, nil, nil
	}
	if literal {
		if !ignoreCase {
			patBytes := []byte(pattern)
			return func(line string) bool {
					return strings.Contains(line, pattern)
				}, func(data []byte) bool {
					return !utf8.Valid(data) || bytes.Contains(data, patBytes)
				}, nil
		}
		// Use the same Unicode case folding as regex searches. Keep the cheaper
		// zero-alloc ASCII path for ordinary source lines.
		re, err := regexp.Compile("(?i)" + regexp.QuoteMeta(pattern))
		if err != nil {
			return nil, nil, fmt.Errorf("invalid literal search pattern: %w", err)
		}
		if !isASCII(pattern) {
			return re.MatchString, func(data []byte) bool {
				return !utf8.Valid(data) || re.Match(data)
			}, nil
		}
		lowerPattern := strings.ToLower(pattern)
		return func(line string) bool {
				if !isASCII(line) {
					return re.MatchString(line)
				}
				return containsASCIIFold(line, lowerPattern)
			}, func(data []byte) bool {
				if isASCII(data) {
					return containsASCIIFold(data, lowerPattern)
				}
				return !utf8.Valid(data) || re.Match(data)
			}, nil
	}
	regexPattern := pattern
	if ignoreCase && !strings.HasPrefix(regexPattern, "(?i)") {
		regexPattern = "(?i)" + regexPattern
	}
	re, err := regexp.Compile(regexPattern)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid regular expression; use literal=true to search exact text: %w", err)
	}
	var fileMayMatch func([]byte) bool
	if !strings.ContainsAny(pattern, "^$") && !strings.Contains(pattern, `\A`) && !strings.Contains(pattern, `\z`) && !strings.Contains(pattern, `\Z`) {
		fileMayMatch = func(data []byte) bool {
			return !utf8.Valid(data) || re.Match(data)
		}
	}
	return re.MatchString, fileMayMatch, nil
}

func runGrep(ctx domaintool.AgentContext, args grepArgs) (string, error) {
	pattern := domaintool.FirstNonEmpty(args.Pattern, args.Query, args.Q)
	globPattern := strings.TrimSpace(args.Glob)
	if pattern == "" && globPattern == "" {
		return "", fmt.Errorf("pattern is required for grep (or provide a glob pattern to list matching files, e.g. glob='*.py')")
	}

	searchPath := domaintool.FirstNonEmpty(args.Path, args.SearchPath, ".")
	safePath, err := ctx.SafePath(searchPath)
	if err != nil {
		return "", err
	}

	limit, err := domaintool.IntegerArgument("limit", args.Limit)
	if err != nil {
		return "", err
	}
	if limit <= 0 {
		limit = limits.For(ctx).GrepDefaultLimit
	} else if limit > limits.For(ctx).GrepMaxLimit {
		limit = limits.For(ctx).GrepMaxLimit
	}

	offset, err := domaintool.IntegerArgument("offset", args.Offset)
	if err != nil {
		return "", err
	}
	if offset < 1 {
		offset = 1
	}

	contextLines, err := domaintool.IntegerArgument("context", args.Context)
	if err != nil {
		return "", err
	}
	contextLines = min(contextLines, 5)

	ignoreCase := args.IgnoreCase || args.IgnoreCaseCamel || args.CaseInsensitive
	if args.CaseSensitive != nil {
		ignoreCase = !*args.CaseSensitive
	} else if args.CaseSensitiveCamel != nil {
		ignoreCase = !*args.CaseSensitiveCamel
	}

	matchFunc, fileMayMatch, err := buildLineMatcher(pattern, args.Literal, ignoreCase)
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

	workspaceRoot := ctx.GetWorkspaceRoot()
	gitIgnore := compileGitIgnore(workspaceRoot, LoadGitIgnore(workspaceRoot))
	var globMatcher compiledGlob
	if globPattern != "" {
		globMatcher = compileGlob(globPattern)
	}

	var out strings.Builder
	shownMatches := 0
	totalMatches := 0
	limitReached := false
	outputSizeReached := false
	maxOutBytes := limits.For(ctx).GrepMaxOutputBytes
	maxLineLen := limits.For(ctx).GrepMaxLineLength
	maxFileBytes := int64(limits.For(ctx).GrepMaxFileBytes)

	appendOutputLine := func(lineStr string) bool {
		if out.Len()+len(lineStr) > maxOutBytes {
			outputSizeReached = true
			return false
		}
		out.WriteString(lineStr)
		return true
	}

	processFile := func(filePath string) error {
		if selectErr := ctx.Context().Err(); selectErr != nil {
			return selectErr
		}

		validated, err := ctx.SafePath(filePath)
		if err != nil || validateSearchPath(validated, workspaceRoot) != nil {
			return nil
		}
		fInfo, err := os.Stat(validated)
		if err != nil {
			return fmt.Errorf("inspect search file %s: %w", filePath, err)
		}
		if !fInfo.Mode().IsRegular() {
			return nil
		}

		relPath := RelSlashPath(workspaceRoot, filePath)
		if pattern == "" {
			totalMatches++
			if totalMatches < offset {
				return nil
			}
			if shownMatches >= limit {
				limitReached = true
				return fs.SkipAll
			}
			if !appendOutputLine(relPath + "\n") {
				return fs.SkipAll
			}
			shownMatches++
			return nil
		}
		if fInfo.Size() == 0 || fInfo.Size() > maxFileBytes {
			return nil
		}

		data, err := storage.ReadFileContext(ctx.Context(), validated, maxFileBytes)
		if err != nil {
			return fmt.Errorf("read search file %s: %w", filePath, err)
		}
		if IsBinary(data) {
			return nil
		}
		bodyBytes := bytes.TrimPrefix(data, utf8BOMBytes)
		if fileMayMatch != nil && !fileMayMatch(bodyBytes) {
			return nil
		}

		var normalized string
		if utf8.Valid(bodyBytes) {
			normalized = string(bodyBytes)
		} else {
			normalized = SanitizeUTF8(bodyBytes)
		}
		if strings.Contains(normalized, "\r\n") {
			normalized = strings.ReplaceAll(normalized, "\r\n", "\n")
		}
		fileLines := strings.Split(normalized, "\n")
		numLines := len(fileLines)

		var matchedIndices []int
		for idx, line := range fileLines {
			if idx%256 == 0 {
				if err := ctx.Context().Err(); err != nil {
					return err
				}
			}
			if matchFunc(line) {
				totalMatches++
				if totalMatches >= offset && totalMatches-offset < limit {
					matchedIndices = append(matchedIndices, idx)
				} else if totalMatches >= offset && totalMatches-offset >= limit {
					limitReached = true
				}
			}
		}

		if len(matchedIndices) == 0 {
			return nil
		}

		if contextLines == 0 {
			for _, idx := range matchedIndices {
				lineContent := file.TruncateLine(fileLines[idx], maxLineLen)
				if !appendOutputLine(fmt.Sprintf("%s:%d: %s\n", relPath, idx+1, lineContent)) {
					return fs.SkipAll
				}
				shownMatches++
			}
		} else {
			matchedSet := make(map[int]bool, len(matchedIndices))
			linesToShow := make(map[int]bool, len(matchedIndices)*(2*contextLines+1))
			for _, mIdx := range matchedIndices {
				matchedSet[mIdx] = true
				start := max(mIdx-contextLines, 0)
				end := min(mIdx+contextLines, numLines-1)
				for c := start; c <= end; c++ {
					linesToShow[c] = true
				}
			}

			nextMatch := 0
			prevLine := -1
			for _, idx := range slices.Sorted(maps.Keys(linesToShow)) {
				for nextMatch < len(matchedIndices) && matchedIndices[nextMatch] < idx {
					nextMatch++
				}
				lineContent := file.TruncateLine(fileLines[idx], maxLineLen)
				isMatch := matchedSet[idx]
				sep := "-"
				if isMatch {
					sep = ":"
				}
				row := fmt.Sprintf("%s:%d%s %s\n", relPath, idx+1, sep, lineContent)
				if prevLine != -1 && idx > prevLine+1 {
					row = "--\n" + row
				}
				if !isMatch && out.Len()+len(row) > maxOutBytes {
					continue
				}
				if !isMatch && nextMatch < len(matchedIndices) {
					// Context must leave room for the next actual match. Otherwise
					// a page could contain only context and never advance its offset.
					match := matchedIndices[nextMatch]
					reserved := len(fmt.Sprintf("%s:%d: %s\n", relPath, match+1, file.TruncateLine(fileLines[match], maxLineLen))) + 3
					if out.Len()+len(row)+reserved > maxOutBytes {
						continue
					}
				}
				if !appendOutputLine(row) {
					return fs.SkipAll
				}
				if isMatch {
					shownMatches++
				}
				prevLine = idx
			}
		}

		if limitReached {
			return fs.SkipAll
		}
		return nil
	}

	if !info.IsDir() {
		if globPattern != "" && !globMatcher.Match(RelSlashPath(workspaceRoot, safePath), filepath.Base(safePath)) {
			return fmt.Sprintf("File does not match glob: %s", globPattern), nil
		}
		if err := processFile(safePath); err != nil && err != fs.SkipAll {
			return "", err
		}
	} else {
		walkErr := filepath.WalkDir(safePath, func(path string, d fs.DirEntry, err error) error {
			if cancelErr := ctx.Context().Err(); cancelErr != nil {
				return cancelErr
			}
			if err != nil {
				if errors.Is(err, os.ErrPermission) || errors.Is(err, os.ErrNotExist) {
					if d != nil && d.IsDir() {
						return filepath.SkipDir
					}
					return nil
				}
				return fmt.Errorf("walk search path %s: %w", path, err)
			}
			if d.Type()&fs.ModeSymlink != 0 {
				return nil
			}
			if skip, skipErr := gitIgnore.shouldSkipWalkEntry(path, d); skip {
				return skipErr
			}
			if globPattern != "" {
				rel := RelSlashPath(workspaceRoot, path)
				relToSearch := RelSlashPath(safePath, path)
				if !globMatcher.Match(rel, d.Name()) && (relToSearch == rel || !globMatcher.Match(relToSearch, d.Name())) {
					return nil
				}
			}
			if err := processFile(path); err != nil {
				if errors.Is(err, os.ErrPermission) || errors.Is(err, os.ErrNotExist) {
					return nil
				}
				return err
			}
			return nil
		})
		if walkErr != nil && walkErr != fs.SkipAll {
			return "", walkErr
		}
	}

	result := out.String()
	if strings.TrimSpace(result) == "" && outputSizeReached {
		return "", fmt.Errorf("matching line exceeds the output budget of %d bytes; narrow the path or increase grep_max_output_bytes", maxOutBytes)
	}
	if strings.TrimSpace(result) == "" {
		if totalMatches > 0 {
			return fmt.Sprintf("No more matches at offset %d (%d matches found).", offset, totalMatches), nil
		}
		if pattern == "" && globPattern != "" {
			return fmt.Sprintf("No files found matching glob: %s", globPattern), nil
		}
		return fmt.Sprintf("No matches found for pattern: %s", pattern), nil
	}

	if limitReached || outputSizeReached {
		next := offset + shownMatches
		if outputSizeReached {
			result += file.GrepOutputNotice(maxOutBytes/1024, shownMatches, totalMatches, next)
		} else {
			result += file.GrepLimitNotice(shownMatches, totalMatches, next)
		}
	}

	return result, nil
}
