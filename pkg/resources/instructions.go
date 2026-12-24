package resources

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gni/loop/pkg/storage"
)

const (
	MaxInstructionFileBytes  = 16 << 10
	MaxTotalInstructionBytes = 16 << 10
)

type Diagnostic struct {
	Path    string `json:"path"`
	Message string `json:"message"`
}

type InstructionFile struct {
	Path    string
	Content string
	Size    int
	Digest  [32]byte
}

type cachedAncestors struct {
	checkedAt time.Time
	dirs      []string
}

type cachedTextFile struct {
	stamp   storage.FileStamp
	content string
}

var (
	instructionsCacheMu sync.Mutex
	ancestorsCache      = make(map[string]cachedAncestors)
	fileContentCache    = make(map[string]cachedTextFile)
)

func ReadCachedTextFile(path string, maxBytes int64) (string, bool, error) {
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		instructionsCacheMu.Lock()
		delete(fileContentCache, path)
		instructionsCacheMu.Unlock()
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if info.Size() > maxBytes {
		return "", true, fmt.Errorf("file exceeds %d KiB", maxBytes>>10)
	}
	instructionsCacheMu.Lock()
	stamp := storage.NewFileStamp(info)
	if cached, ok := fileContentCache[path]; ok && cached.stamp.Matches(info) {
		instructionsCacheMu.Unlock()
		return cached.content, true, nil
	}
	instructionsCacheMu.Unlock()

	data, err := storage.ReadFile(path, maxBytes)
	if err != nil {
		return "", true, err
	}
	text := string(data)
	instructionsCacheMu.Lock()
	if len(fileContentCache) >= 256 {
		clear(fileContentCache)
	}
	fileContentCache[path] = cachedTextFile{stamp: stamp, content: text}
	instructionsCacheMu.Unlock()
	return text, true, nil
}

// Ancestors returns directories from the git root down to workspace. If no git
// root exists, it returns only workspace so Loop never harvests unrelated parent folders.
func Ancestors(workspace string) []string {
	clean := filepath.Clean(workspace)
	now := time.Now()
	instructionsCacheMu.Lock()
	if cached, ok := ancestorsCache[clean]; ok && now.Sub(cached.checkedAt) < time.Second {
		out := slices.Clone(cached.dirs)
		instructionsCacheMu.Unlock()
		return out
	}
	instructionsCacheMu.Unlock()

	var directories []string
	foundGit := false
	for directory := clean; ; directory = filepath.Dir(directory) {
		directories = append(directories, directory)
		if _, err := os.Stat(filepath.Join(directory, ".git")); err == nil {
			foundGit = true
			break
		}
		if filepath.Dir(directory) == directory {
			break
		}
	}
	if !foundGit {
		directories = []string{clean}
	} else {
		for left, right := 0, len(directories)-1; left < right; left, right = left+1, right-1 {
			directories[left], directories[right] = directories[right], directories[left]
		}
	}

	instructionsCacheMu.Lock()
	if len(ancestorsCache) >= 128 {
		clear(ancestorsCache)
	}
	ancestorsCache[clean] = cachedAncestors{checkedAt: now, dirs: slices.Clone(directories)}
	instructionsCacheMu.Unlock()
	return directories
}

// DiscoverInstructions loads only LOOP.md and AGENTS.md from the given directories,
// enforcing per-file and total byte caps so prompt size stays bounded.
func DiscoverInstructions(directories ...string) ([]InstructionFile, []Diagnostic) {
	var files []InstructionFile
	var diagnostics []Diagnostic
	seenDirs := make(map[string]bool, len(directories))
	seenPaths := make(map[string]bool)
	totalBytes := 0

	for _, dir := range directories {
		if dir == "" {
			continue
		}
		cleanDir := filepath.Clean(dir)
		if seenDirs[cleanDir] {
			continue
		}
		seenDirs[cleanDir] = true

		for _, name := range []string{"LOOP.md", "AGENTS.md"} {
			path := filepath.Join(cleanDir, name)
			if seenPaths[path] {
				continue
			}
			text, exists, err := ReadCachedTextFile(path, MaxInstructionFileBytes)
			if !exists && err == nil {
				continue
			}
			seenPaths[path] = true
			if err != nil {
				diagnostics = append(diagnostics, Diagnostic{path, err.Error()})
				continue
			}
			trimmed := strings.TrimSpace(text)
			if trimmed == "" {
				continue
			}
			if totalBytes+len(trimmed) > MaxTotalInstructionBytes {
				remaining := MaxTotalInstructionBytes - totalBytes
				if remaining <= 0 {
					diagnostics = append(diagnostics, Diagnostic{path, "skipped: total instruction budget (16 KiB) reached"})
					continue
				}
				trimmed = truncateUTF8Bytes(trimmed, remaining)
			}
			totalBytes += len(trimmed)
			files = append(files, InstructionFile{
				Path:    path,
				Content: trimmed,
				Size:    len(trimmed),
				Digest:  sha256.Sum256([]byte(trimmed)),
			})
		}
	}
	return files, diagnostics
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func FormatInstructions(files []InstructionFile) string {
	if len(files) == 0 {
		return ""
	}
	var output strings.Builder
	for _, f := range files {
		fmt.Fprintf(&output, "\n\nInstructions (%s):\n%s", f.Path, f.Content)
	}
	return output.String()
}

func InstructionsDigest(files []InstructionFile) [32]byte {
	h := sha256.New()
	for _, f := range files {
		h.Write([]byte(f.Path))
		h.Write([]byte{0})
		h.Write(f.Digest[:])
	}
	var sum [32]byte
	copy(sum[:], h.Sum(nil))
	return sum
}
