package agent

import (
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"loop/pkg/agent/tool"
	filetool "loop/pkg/agent/tool/file"
)

const (
	streamPreviewRunes     = 96
	streamLivePreviewRunes = 4096
	streamPathBytes        = 512
)

// streamedDraft decodes readable argument values and keeps bounded excerpts.
// It does not require the filename to be known and never stores whole files.
type streamedDraft struct {
	toolName         string
	unicodeDigits    string
	unicodeRemaining int
	highSurrogate    rune
	inString         bool
	escaped          bool
	readingKey       bool
	readingBody      bool
	bodyNeedsNewline bool
	valueNext        bool
	objDepth         int
	containerStack   []containerFrame
	key              strings.Builder
	lastKey          string
	readingPath      bool
	pathBuf          strings.Builder
	path             string
	readingTodoField string
	todoFieldBuf     strings.Builder
	todoAction       string
	todoTaskID       string
	todoStatus       string
	edit             bool
	linePrefix       string
	lineStart        bool
	tail             []rune
	liveTail         []rune
	liveHead         int
	pending          strings.Builder
}

type containerFrame struct {
	kind byte // '{' or '['
	key  string
}

func (d *streamedDraft) inArrayKey(target string) bool {
	for i := len(d.containerStack) - 1; i >= 0; i-- {
		if d.containerStack[i].kind == '[' {
			return strings.EqualFold(d.containerStack[i].key, target)
		}
	}
	return false
}

func (d *streamedDraft) currentArrayKey() string {
	for i := len(d.containerStack) - 1; i >= 0; i-- {
		if d.containerStack[i].kind == '[' {
			return strings.ToLower(d.containerStack[i].key)
		}
	}
	return ""
}

func (d *streamedDraft) insideDirectArray() bool {
	return len(d.containerStack) > 0 && d.containerStack[len(d.containerStack)-1].kind == '['
}

func (d *streamedDraft) writeLiteral(s string) {
	for _, r := range s {
		d.appendPlain(r)
	}
}

func (d *streamedDraft) appendVisible(r rune) {
	// Edit previews are proposals, not applied changes. Prefix both sides of
	// each replacement so a streaming edit is readable before execution.
	if d.edit && d.readingBody && d.lineStart {
		for _, prefixRune := range d.linePrefix {
			d.appendPlain(prefixRune)
		}
		d.lineStart = false
	}
	if d.edit && r == '\n' {
		d.lineStart = true
	}
	d.appendPlain(r)
}

func (d *streamedDraft) appendPlain(r rune) {
	if r == '\r' || r == '\t' {
		r = ' '
	}
	if (r < 32 && r != '\n') || r == 127 || r == '\x1b' {
		return
	}
	if len(d.liveTail) < streamLivePreviewRunes {
		d.liveTail = append(d.liveTail, r)
	} else {
		d.liveTail[d.liveHead] = r
		d.liveHead = (d.liveHead + 1) % len(d.liveTail)
	}
	d.pending.WriteRune(r)
	if r == '\n' {
		r = ' '
	}
	if len(d.tail) < streamPreviewRunes {
		d.tail = append(d.tail, r)
	} else {
		copy(d.tail, d.tail[1:])
		d.tail[len(d.tail)-1] = r
	}
}

func (d *streamedDraft) appendJSON(fragment string) {
	normTool := tool.NormalizeName(d.toolName)
	for _, r := range fragment {
		if d.inString {
			if d.unicodeRemaining > 0 {
				d.unicodeDigits += string(r)
				d.unicodeRemaining--
				if d.unicodeRemaining == 0 {
					value, err := strconv.ParseUint(d.unicodeDigits, 16, 16)
					if err == nil {
						d.appendUnicode(rune(value))
					}
				}
				continue
			}
			if d.escaped {
				d.escaped = false
				if r != 'u' && d.highSurrogate != 0 {
					d.appendDecoded(utf8.RuneError)
					d.highSurrogate = 0
				}
				switch r {
				case 'u':
					d.unicodeRemaining = 4
					d.unicodeDigits = ""
				case 'n':
					d.appendDecoded('\n')
				case 't':
					d.appendDecoded('\t')
				case 'r':
					d.appendDecoded('\r')
				case 'b', 'f':
				case '"', '\\', '/':
					d.appendDecoded(r)
				default:
					d.appendDecoded('\\')
					d.appendDecoded(r)
				}

				continue
			}
			if r == '\\' {
				d.escaped = true
				continue
			}
			if r == '"' {
				if d.highSurrogate != 0 {
					d.appendDecoded(utf8.RuneError)
					d.highSurrogate = 0
				}
				if d.readingBody && d.bodyNeedsNewline {
					d.appendPlain('\n')
				}
				if d.edit && d.readingBody && !d.lineStart {
					d.appendPlain('\n')
					d.lineStart = true
				}
				d.inString = false
				if d.readingKey {
					d.lastKey = d.key.String()
					d.key.Reset()
				}
				if d.readingPath {
					rawPath := d.pathBuf.String()
					if cleaned, leaked := filetool.SanitizeLeakedToolPath(rawPath); leaked {
						rawPath = cleaned
					}
					d.path = rawPath
					d.pathBuf.Reset()
				}
				if d.readingTodoField != "" {
					val := strings.TrimSpace(d.todoFieldBuf.String())
					switch d.readingTodoField {
					case "action":
						d.todoAction = val
					case "task_id":
						d.todoTaskID = val
					case "status":
						d.todoStatus = val
					}
					d.todoFieldBuf.Reset()
					d.readingTodoField = ""
				}
				d.readingPath = false
				d.readingKey = false
				d.readingBody = false
				d.bodyNeedsNewline = false
				d.valueNext = false
				continue
			}
			if d.highSurrogate != 0 {
				d.appendDecoded(utf8.RuneError)
				d.highSurrogate = 0
			}
			if d.readingKey {
				d.key.WriteRune(r)
			} else {
				d.appendDecoded(r)
			}
			continue
		}
		switch r {
		case '"':
			d.inString = true
			d.bodyNeedsNewline = false
			isArrayElem := d.insideDirectArray()
			isValue := d.valueNext || isArrayElem
			key := strings.ToLower(d.lastKey)
			if isArrayElem {
				key = d.currentArrayKey()
			}

			d.readingBody = isValue && isDefaultStreamBodyKey(key)
			if normTool == "write" {
				d.readingBody = d.valueNext && (key == "content" || key == "code_content" || key == "codecontent" || key == "write_content" || key == "writecontent" || key == "file_content" || key == "filecontent" || key == "text" || key == "body" || key == "data" || key == "contents")
			} else if normTool == "bash" {
				d.readingBody = d.valueNext && (key == "command" || key == "cmd" || key == "commandline" || key == "script" || key == "arguments")
			} else if normTool == "todo" {
				d.readingBody = d.valueNext && (key == "markdown" || key == "task" || key == "description" || key == "title" || key == "content" || key == "desc" || key == "summary")
				if d.readingBody && key != "markdown" {
					d.writeLiteral("  • ")
					d.bodyNeedsNewline = true
				}
			} else if normTool == "create_subagent" {
				d.readingBody = false
				if isArrayElem && key == "skill_names" || (isArrayElem && key == "skills") {
					d.readingBody = true
					d.writeLiteral("  skill: ")
					d.bodyNeedsNewline = true
				} else if d.valueNext {
					inInlineSkills := d.inArrayKey("inline_skills")
					switch key {
					case "system_prompt", "instructions", "instruction", "prompt", "role":
						d.readingBody = true
						d.bodyNeedsNewline = true
						if inInlineSkills {
							d.writeLiteral("    ")
						}
					case "description":
						d.readingBody = true
						d.bodyNeedsNewline = true
						if inInlineSkills {
							d.writeLiteral("    ")
						}
					case "name":
						if inInlineSkills {
							d.readingBody = true
							d.writeLiteral("  • skill: ")
							d.bodyNeedsNewline = true
						}
					}
				}
			} else if strings.HasPrefix(normTool, "subagent__") {
				d.readingBody = false
				if isArrayElem && (key == "constraints" || key == "relevant_paths") {
					d.readingBody = true
					d.writeLiteral("  - ")
					d.bodyNeedsNewline = true
				} else if d.valueNext {
					switch key {
					case "prompt", "output_contract":
						d.readingBody = true
						d.bodyNeedsNewline = true
					}
				}
			} else if normTool == "ask_user" {
				d.readingBody = false
				if d.valueNext {
					switch key {
					case "question":
						d.readingBody = true
						d.bodyNeedsNewline = true
					case "label":
						d.readingBody = true
						d.writeLiteral("  • ")
						d.bodyNeedsNewline = true
					case "description":
						d.readingBody = true
						d.writeLiteral("    ")
						d.bodyNeedsNewline = true
					}
				}
			} else if d.edit && d.valueNext {
				switch key {
				case "oldtext", "old_text", "old_string", "oldstring", "old", "old_str", "oldstr", "search", "targetcontent", "target_content":
					d.readingBody = true
					d.linePrefix = "- "
					d.lineStart = true
				case "newtext", "new_text", "new_string", "newstring", "new", "new_str", "newstr", "replace", "replacementcontent", "replacement_content":
					d.readingBody = true
					d.linePrefix = "+ "
					d.lineStart = true
				}
			} else if d.readingBody && normTool != "write" && normTool != "bash" {
				d.bodyNeedsNewline = true
			}

			allowPathUpdate := d.objDepth <= 1 || (d.objDepth == 2 && isWrapperObjectContainer(d.containerStack))
			d.readingTodoField = ""
			if normTool == "todo" && d.valueNext && d.objDepth <= 1 {
				switch key {
				case "action", "op", "operation", "command":
					d.readingTodoField = "action"
					d.todoFieldBuf.Reset()
				case "task_id", "taskid", "id":
					d.readingTodoField = "task_id"
					d.todoFieldBuf.Reset()
				case "status", "state":
					d.readingTodoField = "status"
					d.todoFieldBuf.Reset()
				}
			}
			d.readingPath = d.valueNext && allowPathUpdate && normTool != "todo" && (key == "path" || key == "file_path" || key == "filename" || key == "pattern" || key == "query" || key == "url" || key == "name" || key == "task_id" || key == "agent_name" || key == "subagent_name")
			if normTool == "write" || normTool == "edit" {
				d.readingPath = d.valueNext && allowPathUpdate && filetool.IsFilePathKey(key)
			}
			// Never treat the top-level path key as both path and body simultaneously.
			if d.readingPath {
				d.readingBody = false
				d.bodyNeedsNewline = false
			}
			d.readingKey = !isValue
		case ':':
			d.valueNext = true
		case ',':
			d.valueNext = false
			// A later content field represents a different value.
		case '{':
			d.objDepth++
			d.containerStack = append(d.containerStack, containerFrame{kind: '{', key: d.lastKey})
			// A nested object or array consumes its parent's value. Without
			// resetting valueNext, keys inside edit.updates are mistaken for
			// string values and no replacement text is ever previewed.
			d.valueNext = false
			d.lastKey = ""
		case '[':
			d.containerStack = append(d.containerStack, containerFrame{kind: '[', key: d.lastKey})
			d.valueNext = false
			d.lastKey = ""
		case '}':
			if d.objDepth > 0 {
				d.objDepth--
			}
			if n := len(d.containerStack); n > 0 {
				d.containerStack = d.containerStack[:n-1]
			}
			d.valueNext = false
		case ']':
			if n := len(d.containerStack); n > 0 {
				d.containerStack = d.containerStack[:n-1]
			}
			d.valueNext = false
		}
	}
}

func isDefaultStreamBodyKey(key string) bool {
	switch key {
	case "content", "body", "text", "question", "prompt",
		"system_prompt", "instructions", "instruction", "role",
		"message", "code", "script", "sql", "command",
		"markdown", "yaml", "json", "payload", "data", "input",
		"description", "summary", "output_contract":
		return true
	default:
		return false
	}
}

func (d *streamedDraft) appendUnicode(r rune) {
	if d.highSurrogate != 0 {
		high := d.highSurrogate
		d.highSurrogate = 0
		if r >= 0xdc00 && r <= 0xdfff {
			d.appendDecoded(utf16.DecodeRune(high, r))
			return
		}
		d.appendDecoded(utf8.RuneError)
	}
	if r >= 0xd800 && r <= 0xdbff {
		d.highSurrogate = r
		return
	}
	if r >= 0xdc00 && r <= 0xdfff {
		r = utf8.RuneError
	}
	d.appendDecoded(r)
}

func (d *streamedDraft) appendDecoded(r rune) {
	if d.readingKey {
		d.key.WriteRune(r)
		return
	}
	if d.readingBody {
		d.appendVisible(r)
	}
	if d.readingTodoField != "" && d.todoFieldBuf.Len() < streamPathBytes {
		if r == '\n' || r == '\r' {
			d.readingTodoField = ""
		} else {
			d.todoFieldBuf.WriteRune(r)
		}
	}
	if d.readingPath && d.pathBuf.Len() < streamPathBytes {
		if r == '\n' || r == '\r' {
			// A real file path/identifier never spans multiple lines; stop here
			// so server-side XML tool-call bleeds do not pollute the live header.
			d.readingPath = false
			return
		}
		d.pathBuf.WriteRune(r)
		rawPath := d.pathBuf.String()
		if cleaned, leaked := filetool.SanitizeLeakedToolPath(rawPath); leaked {
			d.path = cleaned
			d.readingPath = false
			return
		}
		d.path = rawPath
	}
}

func isWrapperObjectContainer(stack []containerFrame) bool {
	if len(stack) < 2 || stack[len(stack)-1].kind != '{' {
		return false
	}
	switch strings.ToLower(stack[len(stack)-1].key) {
	case "input", "parameters", "arguments", "edit", "write", "read", "params", "tool_input":
		return true
	default:
		return false
	}
}

func (d *streamedDraft) todoTargetLabel() string {
	id := strings.TrimSpace(d.todoTaskID)
	status := strings.TrimSpace(d.todoStatus)
	action := strings.ToLower(strings.TrimSpace(d.todoAction))
	if id != "" {
		if status != "" {
			return id + " -> " + status
		}
		if action != "" {
			return action + " " + id
		}
		return id
	}
	if status != "" {
		return status
	}
	return ""
}

func (d *streamedDraft) preview() string { return string(d.tail) }

// livePreview keeps a bounded tail of the generated body, including newlines.
// It is a display value only, not a tool argument or executable source.
func (d *streamedDraft) livePreview() string {
	if d.liveHead == 0 {
		return string(d.liveTail)
	}
	var b strings.Builder
	b.Grow(len(d.liveTail))
	b.WriteString(string(d.liveTail[d.liveHead:]))
	b.WriteString(string(d.liveTail[:d.liveHead]))
	return b.String()
}

// takeDelta emits each printable body character once, even when the JSON
// content value is split at arbitrary SSE chunk boundaries.
func (d *streamedDraft) takeDelta() string {
	value := d.pending.String()
	d.pending.Reset()
	return value
}
