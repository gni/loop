package stream

import (
	"bytes"
	"io"
	"path/filepath"
	"strings"

	"github.com/gni/loop/pkg/ui/style"
)

type ScrollReplacer interface {
	ReplaceScrollLineBack(linesBack int, content string) bool
}

func DetectLangFromContent(content string) string {
	for rawLine := range strings.SplitSeq(content, "\n") {
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "/*") {
			continue
		}

		if strings.HasPrefix(trimmed, "#!") {
			lower := strings.ToLower(trimmed)
			switch {
			case strings.Contains(lower, "python"):
				return "python"
			case strings.Contains(lower, "bash"), strings.Contains(lower, "sh"):
				return "bash"
			case strings.Contains(lower, "node"):
				return "javascript"
			case strings.Contains(lower, "ruby"):
				return "ruby"
			}
		}

		switch {
		case strings.HasPrefix(trimmed, "from ") && strings.Contains(trimmed, " import "):
			return "python"
		case strings.HasPrefix(trimmed, "import "):
			if strings.Contains(trimmed, " from '") || strings.Contains(trimmed, ` from "`) || strings.Contains(trimmed, "{") {
				return "typescript"
			}
			return "python"
		case strings.HasPrefix(trimmed, "def "), strings.HasPrefix(trimmed, "async def "),
			(strings.HasPrefix(trimmed, "class ") && strings.HasSuffix(trimmed, ":")),
			strings.HasPrefix(trimmed, "@pytest."), strings.HasPrefix(trimmed, "@app."), strings.HasPrefix(trimmed, "@router."):
			return "python"
		case strings.HasPrefix(trimmed, "package "), strings.HasPrefix(trimmed, "func "),
			(strings.HasPrefix(trimmed, "type ") && (strings.HasSuffix(trimmed, "struct {") || strings.HasSuffix(trimmed, "interface {"))):
			return "go"
		case strings.HasPrefix(trimmed, "fn "), strings.HasPrefix(trimmed, "pub fn "),
			strings.HasPrefix(trimmed, "use std::"), strings.HasPrefix(trimmed, "use crate::"),
			strings.HasPrefix(trimmed, "pub struct "), strings.HasPrefix(trimmed, "impl "):
			return "rust"
		case strings.HasPrefix(trimmed, "export default "), strings.HasPrefix(trimmed, "export const "),
			strings.HasPrefix(trimmed, "export function "), strings.HasPrefix(trimmed, "export interface "),
			strings.HasPrefix(trimmed, "export type "), (strings.HasPrefix(trimmed, "const ") && strings.Contains(trimmed, "require(")):
			return "typescript"
		case strings.HasPrefix(trimmed, "module.exports"), strings.HasPrefix(trimmed, "async function "),
			strings.HasPrefix(trimmed, "function "), strings.HasPrefix(trimmed, `"use strict"`),
			(strings.HasPrefix(trimmed, "const ") && strings.Contains(trimmed, " = ")),
			(strings.HasPrefix(trimmed, "let ") && strings.Contains(trimmed, " = ")):
			return "javascript"
		case strings.HasPrefix(trimmed, "<!DOCTYPE"), strings.HasPrefix(trimmed, "<html"), strings.HasPrefix(trimmed, "<?xml"):
			return "html"
		case strings.HasPrefix(trimmed, "---"), strings.HasPrefix(trimmed, "version:"), strings.HasPrefix(trimmed, "services:"):
			return "yaml"
		case strings.HasPrefix(trimmed, "{"), strings.HasPrefix(trimmed, "["):
			return "json"
		case strings.HasPrefix(trimmed, "#include <"), strings.HasPrefix(trimmed, `#include "`):
			return "c"
		}

		upper := strings.ToUpper(trimmed)
		if strings.HasPrefix(upper, "SELECT ") || strings.HasPrefix(upper, "CREATE TABLE ") || strings.HasPrefix(upper, "INSERT INTO ") {
			return "sql"
		}
		break
	}
	return ""
}

func DetectLangFromPath(path string) string {
	switch strings.ToLower(filepath.Base(path)) {
	case "dockerfile":
		return "dockerfile"
	case "makefile":
		return "makefile"
	case "go.mod", "go.sum":
		return "go"
	case "cargo.toml", "cargo.lock":
		return "toml"
	case ".gitignore", ".env":
		return "bash"
	}
	if ext := filepath.Ext(path); len(ext) > 1 {
		return ext[1:]
	}
	return "plaintext"
}

func GetNewlineCount(w io.Writer) int {
	if counter, ok := style.FindWriter[interface{ GetCount() int }](w); ok {
		return counter.GetCount()
	}
	if bb, ok := style.FindWriter[interface{ Bytes() []byte }](w); ok {
		return bytes.Count(bb.Bytes(), []byte{'\n'})
	}
	return -1
}

// CanReplaceTrackedStreamLine reports whether a previously rendered output row
// can be updated without moving the terminal cursor. Ordinary pipes cannot.
func CanReplaceTrackedStreamLine(w io.Writer) bool {
	if findScrollReplacer(w) != nil {
		return true
	}
	_, ok := style.FindWriter[interface{ Bytes() []byte }](w)
	return ok
}

func ReplaceTrackedStreamLine(w io.Writer, line int, content string) bool {
	if line < 0 {
		return false
	}
	currentLine := GetNewlineCount(w)
	if currentLine < line {
		return false
	}
	if replacer := findScrollReplacer(w); replacer != nil {
		return replacer.ReplaceScrollLineBack(currentLine-line, content)
	}
	if buf, ok := style.FindWriter[interface {
		String() string
		Reset()
		WriteString(string) (int, error)
	}](w); ok {
		lines := strings.Split(buf.String(), "\n")
		if line >= 0 && line < len(lines) {
			lines[line] = content
			buf.Reset()
			_, _ = buf.WriteString(strings.Join(lines, "\n"))
			return true
		}
	}
	return false
}

func findScrollReplacer(w io.Writer) ScrollReplacer {
	if r, ok := style.FindWriter[ScrollReplacer](w); ok {
		return r
	}
	return nil
}
