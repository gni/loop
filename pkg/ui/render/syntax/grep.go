package syntax

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/gni/loop/pkg/ui/style"
)

// Native grep uses path:line: source for matches and path:line- source for
// context. Parse the prefix separately so filenames are not treated as code.
var grepSourceLine = regexp.MustCompile(`^(.+?):([0-9]+)([:-]) (.*)$`)

// Bash grep/rg/git-grep often omit the space after the delimiter (path:line:code).
var bashGrepSourceLine = regexp.MustCompile(`^([^:\s][^:]*):([0-9]+)([:-])(.*)$`)

func HighlightGrepBody(body string, theme style.UITheme) string {
	return highlightGrepBody(body, theme, false)
}

func highlightGrepBody(body string, theme style.UITheme, bashStyle bool) string {
	if style.IsSyntaxDisabled(theme.ChromaStyle) || style.ChromaFormatterName() == "" || len(body) > maxHighlightBytes {
		return body
	}
	var result strings.Builder
	result.Grow(len(body))
	var previousPath, prefix, language string
	previousLine := 0
	var pathStyle, metaStyle, textStyle style.Style
	if bashStyle {
		pathStyle = style.NewStyle().Foreground(theme.Secondary)
		metaStyle = style.NewStyle().Foreground(theme.TextMuted)
	} else {
		textStyle = style.NewStyle().Foreground(theme.Text)
	}
	for _, raw := range strings.SplitAfter(body, "\n") {
		if raw == "" {
			continue
		}
		line := strings.TrimSuffix(raw, "\n")
		cr := ""
		if bashStyle {
			if before, ok := strings.CutSuffix(line, "\r"); ok {
				line = before
				cr = "\r"
			}
		}
		nl := raw[len(line)+len(cr):]
		var path string
		var number, codeStart int
		var ok bool
		if bashStyle {
			path, number, codeStart, ok = parseBashGrepLine(line)
		} else if match := grepSourceLine.FindStringSubmatchIndex(line); match != nil {
			path = line[match[2]:match[3]]
			if n, err := strconv.Atoi(line[match[4]:match[5]]); err == nil && n >= 1 {
				number, codeStart, ok = n, match[8], true
			}
		}
		if !ok {
			result.WriteString(raw)
			previousPath, prefix = "", ""
			continue
		}
		if path != previousPath {
			language = ResolveSyntaxLanguage(path, "")
		}
		if path != previousPath || number != previousLine+1 {
			prefix = ""
		}
		code := line[codeStart:]
		coloredCode := highlightSyntaxFragment(prefix, code, language, theme.ChromaStyle)
		if bashStyle {
			coloredLine := pathStyle.Render(path) + metaStyle.Render(line[len(path):codeStart]) + coloredCode
			if style.StripAnsi(coloredLine) == line {
				result.WriteString(coloredLine)
				result.WriteString(cr)
				result.WriteString(nl)
			} else {
				result.WriteString(raw)
			}
		} else if coloredCode != code {
			result.WriteString(textStyle.Render(line[:codeStart]))
			result.WriteString(coloredCode)
			result.WriteString(nl)
		} else {
			result.WriteString(raw)
		}
		prefix = syntaxContextTail(prefix + code + "\n")
		previousPath, previousLine = path, number
	}
	return result.String()
}

// LooksLikeBashGrepOutput reports whether body contains path:line:code lines
// whose file paths map to a recognized syntax language.
func LooksLikeBashGrepOutput(body string) bool {
	checked := 0
	for raw := range strings.SplitSeq(body, "\n") {
		line := strings.TrimSuffix(raw, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		checked++
		if _, _, _, ok := parseBashGrepLine(line); ok {
			return true
		}
		if checked >= 8 {
			break
		}
	}
	return false
}

func parseBashGrepLine(line string) (path string, lineNo int, codeStart int, ok bool) {
	match := bashGrepSourceLine.FindStringSubmatchIndex(line)
	if match == nil {
		return "", 0, 0, false
	}
	path = line[match[2]:match[3]]
	// Avoid matching timestamps or URLs like http://host:8080/path.
	if strings.Contains(path, "://") {
		return "", 0, 0, false
	}
	number, err := strconv.Atoi(line[match[4]:match[5]])
	if err != nil || number < 1 {
		return "", 0, 0, false
	}
	lang := ResolveSyntaxLanguage(path, "")
	if lang == "" || lang == "plaintext" {
		return "", 0, 0, false
	}
	return path, number, match[8], true
}

// HighlightBashGrepBody highlights grep/rg/git-grep output from bash commands,
// styling file:line: prefixes separately from syntax-highlighted code content.
func HighlightBashGrepBody(body string, theme style.UITheme) string {
	return highlightGrepBody(body, theme, true)
}
