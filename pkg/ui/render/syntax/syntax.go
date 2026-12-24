package syntax

import (
	"bytes"
	"container/list"
	"crypto/sha256"
	"io"
	"path/filepath"
	"strings"
	"sync"

	"github.com/alecthomas/chroma/v2"
	"github.com/alecthomas/chroma/v2/formatters"
	"github.com/alecthomas/chroma/v2/lexers"
	"github.com/alecthomas/chroma/v2/styles"

	"github.com/gni/loop/pkg/ui/style"
)

const (
	highlightCacheMaxEntries   = 256
	highlightCacheMaxBytes     = 16 << 20 // 16 MiB total cached highlighted output
	highlightCacheMaxItemBytes = 2 << 20  // skip caching single outputs > 2 MiB
	maxHighlightBytes          = 24 << 10 // avoid synchronous Chroma stalls on huge reads
	maxHighlightLines          = 400
)

type highlightCacheKey struct {
	formatter   string
	chromaStyle string
	lang        string
	sourceLen   int
	sourceHash  [sha256.Size]byte
}

type highlightCacheEntry struct {
	key   highlightCacheKey
	value string
}

type highlightCacheStore struct {
	mu      sync.Mutex
	entries map[highlightCacheKey]*list.Element
	order   *list.List
	bytes   int
}

func (c *highlightCacheStore) get(key highlightCacheKey) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		return "", false
	}
	elem, ok := c.entries[key]
	if !ok {
		return "", false
	}
	c.order.MoveToFront(elem)
	return elem.Value.(*highlightCacheEntry).value, true
}

func (c *highlightCacheStore) put(key highlightCacheKey, value string) {
	if len(value) > highlightCacheMaxItemBytes {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[highlightCacheKey]*list.Element, highlightCacheMaxEntries)
		c.order = list.New()
	}
	if elem, exists := c.entries[key]; exists {
		entry := elem.Value.(*highlightCacheEntry)
		c.bytes += len(value) - len(entry.value)
		entry.value = value
		c.order.MoveToFront(elem)
		return
	}
	for c.order.Len() > 0 && (len(c.entries) >= highlightCacheMaxEntries || c.bytes+len(value) > highlightCacheMaxBytes) {
		oldest := c.order.Back()
		c.order.Remove(oldest)
		entry := oldest.Value.(*highlightCacheEntry)
		c.bytes -= len(entry.value)
		delete(c.entries, entry.key)
	}
	elem := c.order.PushFront(&highlightCacheEntry{key: key, value: value})
	c.entries[key] = elem
	c.bytes += len(value)
}

var (
	lexerNameCache    sync.Map // string -> string (resolved Chroma lexer name)
	lexerObjCache     sync.Map // string -> chroma.Lexer (coalesced)
	styleObjCache     sync.Map // string -> *chroma.Style
	formatterObjCache sync.Map // string -> chroma.Formatter
	highlightCache    highlightCacheStore
)

func cachedFormatterByName(name string) chroma.Formatter {
	if v, ok := formatterObjCache.Load(name); ok {
		if f, ok := v.(chroma.Formatter); ok {
			return f
		}
		return nil
	}
	f := formatters.Get(name)
	formatterObjCache.Store(name, f)
	return f
}

var syntaxAliases = map[string]string{
	"md":         "markdown",
	"mdx":        "markdown",
	"yml":        "yaml",
	"jsonc":      "json",
	"js":         "javascript",
	"mjs":        "javascript",
	"cjs":        "javascript",
	"node":       "javascript",
	"ts":         "typescript",
	"tsx":        "typescript",
	"mts":        "typescript",
	"cts":        "typescript",
	"astro":      "html",
	"svelte":     "html",
	"htm":        "html",
	"py":         "python",
	"py3":        "python",
	"python3":    "python",
	"sh":         "bash",
	"zsh":        "bash",
	"shell":      "bash",
	"golang":     "go",
	"rs":         "rust",
	"rb":         "ruby",
	"pl":         "perl",
	"scss":       "css",
	"svg":        "xml",
	"patch":      "diff",
	"h":          "c",
	"cxx":        "cpp",
	"cc":         "cpp",
	"dockerfile": "docker",
	"make":       "makefile",
	"cfg":        "ini",
	"conf":       "ini",
}

var heredocCanonicalLangs = map[string]bool{
	"python": true, "javascript": true, "typescript": true, "json": true,
	"yaml": true, "toml": true, "sql": true, "bash": true, "go": true,
	"rust": true, "ruby": true, "perl": true, "php": true, "lua": true,
	"html": true, "css": true, "xml": true, "markdown": true, "diff": true,
	"c": true, "cpp": true, "java": true, "docker": true, "makefile": true,
	"ini": true,
}

func normalizeSyntaxAlias(lang string) string {
	key := strings.ToLower(strings.TrimSpace(lang))
	if canonical, ok := syntaxAliases[key]; ok {
		return canonical
	}
	return key
}

func cachedLexerByName(lang string) chroma.Lexer {
	key := normalizeSyntaxAlias(lang)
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
// and completed tool output using filename/extension lookup only (no slow
// full-registry content scanning).
func ResolveSyntaxLanguage(name, _ string) string {
	name = strings.TrimSpace(name)
	if name == "" || strings.EqualFold(name, "plaintext") {
		return "plaintext"
	}
	base := filepath.Base(name)
	ext := strings.ToLower(filepath.Ext(base))
	if ext != "" {
		if canonical, ok := syntaxAliases[strings.TrimPrefix(ext, ".")]; ok {
			switch canonical {
			case "html", "markdown", "javascript", "typescript":
				return canonical
			}
		}
	}
	cacheKey := strings.ToLower(base)
	if ext != "" && !strings.EqualFold(base, "makefile") && !strings.EqualFold(base, "dockerfile") {
		cacheKey = "ext:" + ext
	}
	if v, ok := lexerNameCache.Load(cacheKey); ok {
		if resolved := v.(string); resolved != "" {
			return resolved
		}
		return "plaintext"
	}
	resolved := ""
	if lexer := lexers.Match(base); lexer != nil && lexer != lexers.Fallback {
		resolved = lexer.Config().Name
	} else if lexer := lexers.Get(name); lexer != nil && lexer != lexers.Fallback {
		resolved = lexer.Config().Name
	} else if ext == "" {
		if lexer := lexers.Match("file." + strings.TrimPrefix(base, ".")); lexer != nil && lexer != lexers.Fallback {
			resolved = lexer.Config().Name
		}
	}
	lexerNameCache.Store(cacheKey, resolved)
	if resolved != "" {
		return resolved
	}
	return "plaintext"
}

// Highlight renders syntax-highlighted text using memoized Chroma lexers and
// styles instead of scanning the global lexer registry on every call.
func Highlight(w io.Writer, source, lang, chromaStyle string) error {
	if source == "" || style.IsSyntaxDisabled(chromaStyle) || lang == "" || strings.EqualFold(lang, "plaintext") {
		_, err := io.WriteString(w, source)
		return err
	}
	if len(source) > maxHighlightBytes || strings.Count(source, "\n") > maxHighlightLines {
		_, err := io.WriteString(w, source)
		return err
	}
	formatterName := style.ChromaFormatterName()
	if formatterName == "" {
		_, err := io.WriteString(w, source)
		return err
	}
	var cacheKey highlightCacheKey
	useCache := len(source) >= 256
	if useCache {
		h := sha256.New()
		_, _ = io.WriteString(h, source)
		cacheKey = highlightCacheKey{
			formatter:   formatterName,
			chromaStyle: chromaStyle,
			lang:        lang,
			sourceLen:   len(source),
		}
		h.Sum(cacheKey.sourceHash[:0])
		if cached, ok := highlightCache.get(cacheKey); ok {
			_, err := io.WriteString(w, cached)
			return err
		}
	}
	lexer := cachedLexerByName(lang)
	st := cachedChromaStyle(chromaStyle)
	var candidateBuf [3]string
	nCand := 0
	candidateBuf[nCand] = formatterName
	nCand++
	if formatterName != "terminal256" {
		candidateBuf[nCand] = "terminal256"
		nCand++
	}
	if formatterName != "terminal16" {
		candidateBuf[nCand] = "terminal16"
		nCand++
	}
	var lastErr error
	for _, name := range candidateBuf[:nCand] {
		formatter := cachedFormatterByName(name)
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
		if useCache {
			highlightCache.put(cacheKey, buf.String())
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
	if source == "" || style.IsSyntaxDisabled(chromaStyle) || lang == "" || strings.EqualFold(lang, "plaintext") {
		_, err := io.WriteString(w, source)
		return err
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
