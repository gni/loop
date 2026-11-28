package syntax

import (
	"bytes"
	"io"
	"path/filepath"
	"strings"
	"sync"

	"github.com/alecthomas/chroma/v3"
	"github.com/alecthomas/chroma/v3/formatters"
	"github.com/alecthomas/chroma/v3/lexers"
	"github.com/alecthomas/chroma/v3/styles"

	"loop/pkg/ui/style"
)

var (
	lexerNameCache sync.Map // string -> string (resolved Chroma lexer name)
	lexerObjCache  sync.Map // string -> chroma.Lexer (coalesced)
	styleObjCache  sync.Map // string -> *chroma.Style
)

func cachedLexerByName(lang string) chroma.Lexer {
	key := strings.ToLower(strings.TrimSpace(lang))
	switch key {
	case "md":
		key = "markdown"
	case "yml":
		key = "yaml"
	case "js":
		key = "javascript"
	case "ts":
		key = "typescript"
	case "py":
		key = "python"
	case "sh":
		key = "bash"
	}
	if key == "" {
		return lexers.Fallback
	}
	if v, ok := lexerObjCache.Load(key); ok {
		return v.(chroma.Lexer)
	}
	lexer := lexers.Get(key)
	if lexer == nil {
		lexer = lexers.Fallback
	}
	lexer = chroma.Coalesce(lexer)
	lexerObjCache.Store(key, lexer)
	return lexer
}

func cachedChromaStyle(name string) *chroma.Style {
	if name == "" {
		name = "github-dark"
	}
	if v, ok := styleObjCache.Load(name); ok {
		return v.(*chroma.Style)
	}
	st := styles.Get(name)
	if st == nil {
		st = styles.Fallback
	}
	styleObjCache.Store(name, st)
	return st
}

// ResolveSyntaxLanguage selects the Chroma lexer used by both live tool previews
// and completed tool output. The filename takes precedence over content guesses.
func ResolveSyntaxLanguage(name, source string) string {
	name = strings.TrimSpace(name)
	if name != "" && !strings.EqualFold(name, "plaintext") {
		base := filepath.Base(name)
		cacheKey := strings.ToLower(base)
		if ext := filepath.Ext(base); ext != "" && !strings.EqualFold(base, "makefile") && !strings.EqualFold(base, "dockerfile") {
			cacheKey = "ext:" + strings.ToLower(ext)
		}
		if v, ok := lexerNameCache.Load(cacheKey); ok {
			if resolved := v.(string); resolved != "" {
				return resolved
			}
		} else {
			resolved := ""
			if lexer := lexers.Match(base); lexer != nil && lexer != lexers.Fallback {
				resolved = lexer.Config().Name
			} else if lexer := lexers.Get(name); lexer != nil && lexer != lexers.Fallback {
				resolved = lexer.Config().Name
			} else if filepath.Ext(base) == "" {
				if lexer := lexers.Match("file." + strings.TrimPrefix(base, ".")); lexer != nil && lexer != lexers.Fallback {
					resolved = lexer.Config().Name
				}
			}
			lexerNameCache.Store(cacheKey, resolved)
			if resolved != "" {
				return resolved
			}
		}
	}
	// Source-only detection is a fallback for filenames unknown to Chroma.
	// Small fragments are often ambiguous, especially during streaming.
	if len(source) >= 80 {
		if lexer := lexers.Analyse(source); lexer != nil && lexer != lexers.Fallback {
			return lexer.Config().Name
		}
	}
	return "plaintext"
}

// Highlight renders syntax-highlighted text using memoized Chroma lexers and
// styles instead of scanning the global lexer registry on every call.
func Highlight(w io.Writer, source, lang, chromaStyle string) error {
	formatterName := style.ChromaFormatterName()
	if formatterName == "" {
		_, err := io.WriteString(w, source)
		return err
	}
	lexer := cachedLexerByName(lang)
	st := cachedChromaStyle(chromaStyle)
	candidates := []string{formatterName}
	if formatterName != "terminal256" {
		candidates = append(candidates, "terminal256")
	}
	if formatterName != "terminal16" {
		candidates = append(candidates, "terminal16")
	}
	var lastErr error
	for _, name := range candidates {
		formatter := formatters.Get(name)
		if formatter == nil {
			continue
		}
		iter, err := lexer.Tokenise(nil, source)
		if err != nil {
			lastErr = err
			continue
		}
		var buf bytes.Buffer
		if err := formatter.Format(&buf, st, iter); err != nil {
			lastErr = err
			continue
		}
		_, err = w.Write(buf.Bytes())
		return err
	}
	if lastErr != nil {
		return lastErr
	}
	_, err := io.WriteString(w, source)
	return err
}

// HighlightWithoutTrailingNewline highlights source without adding a newline.
func HighlightWithoutTrailingNewline(w io.Writer, source, lang, chromaStyle string) error {
	if strings.Contains(source, "\x1b") {
		source = style.StripAnsi(source)
	}
	var buf bytes.Buffer
	if err := Highlight(&buf, source, lang, chromaStyle); err != nil {
		_, writeErr := io.WriteString(w, source)
		return writeErr
	}
	data := buf.Bytes()
	if !strings.Contains(source, "\n") {
		var stripped []byte
		for _, b := range data {
			if b != '\n' && b != '\r' {
				stripped = append(stripped, b)
			}
		}
		data = stripped
	}
	_, err := w.Write(data)
	return err
}
