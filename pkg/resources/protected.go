package resources

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

func isCaseInsensitiveFS() bool {
	return runtime.GOOS == "darwin" || runtime.GOOS == "windows"
}

// SamePath compares two cleaned paths using host filesystem case rules.
func SamePath(a, b string) bool {
	if isCaseInsensitiveFS() {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// WithinRoot reports whether target is equal to or nested beneath cleanRoot.
func WithinRoot(cleanRoot, target string) bool {
	if SamePath(target, cleanRoot) {
		return true
	}
	prefix := cleanRoot
	if !strings.HasSuffix(prefix, string(filepath.Separator)) {
		prefix += string(filepath.Separator)
	}
	if isCaseInsensitiveFS() {
		return strings.HasPrefix(strings.ToLower(target), strings.ToLower(prefix))
	}
	return strings.HasPrefix(target, prefix)
}

func firstSubpathSegment(root, target string) string {
	rootParts := strings.Split(strings.TrimSuffix(filepath.ToSlash(filepath.Clean(root)), "/"), "/")
	targetParts := strings.Split(strings.TrimSuffix(filepath.ToSlash(filepath.Clean(target)), "/"), "/")
	if len(targetParts) <= len(rootParts) {
		return "."
	}
	return targetParts[len(rootParts)]
}

// ResolveExistingAncestorSymlinks resolves symlinks along the deepest existing
// ancestor of cleanTarget so non-existent leaf paths are still checked against
// the real directory they would land inside.
func ResolveExistingAncestorSymlinks(cleanTarget, inputPath string) (string, error) {
	current := cleanTarget
	for range 40 {
		ancestor := current
		followedLink := false
		for {
			realAncestor, resolveErr := filepath.EvalSymlinks(ancestor)
			if resolveErr == nil {
				rel, relErr := filepath.Rel(ancestor, current)
				if relErr != nil {
					return "", fmt.Errorf("cannot resolve path '%s': %w", inputPath, relErr)
				}
				return filepath.Clean(filepath.Join(realAncestor, rel)), nil
			}
			if !os.IsNotExist(resolveErr) {
				return "", fmt.Errorf("cannot resolve path '%s': %w", inputPath, resolveErr)
			}
			if info, lstatErr := os.Lstat(ancestor); lstatErr == nil && info.Mode()&os.ModeSymlink != 0 {
				linkTarget, readErr := os.Readlink(ancestor)
				if readErr != nil {
					return "", fmt.Errorf("cannot resolve symlink '%s': %w", inputPath, readErr)
				}
				rel, relErr := filepath.Rel(ancestor, current)
				if relErr != nil {
					return "", fmt.Errorf("cannot resolve path '%s': %w", inputPath, relErr)
				}
				if !filepath.IsAbs(linkTarget) {
					linkTarget = filepath.Join(filepath.Dir(ancestor), linkTarget)
				}
				current = filepath.Clean(filepath.Join(linkTarget, rel))
				followedLink = true
				break
			}
			parent := filepath.Dir(ancestor)
			if parent == ancestor {
				return "", fmt.Errorf("cannot resolve existing ancestor of '%s'", inputPath)
			}
			ancestor = parent
		}
		if !followedLink {
			break
		}
	}
	return "", fmt.Errorf("too many symlink levels resolving '%s'", inputPath)
}

// IsProtectedRuntimeName reports whether a filename inside a runtime directory
// stores credentials, configuration, recovery journals, or lock state.
func IsProtectedRuntimeName(name string) bool {
	lower := strings.ToLower(name)
	switch lower {
	case "auth.json", "config.json", "mcp.json", "providers.json", "packages.json", "pqc.vault.json", ".config-recovery.json":
		return true
	}
	return strings.HasPrefix(lower, ".loop-config-") || strings.HasSuffix(lower, ".lock")
}

func isProtectedRuntimeDirName(name string) bool {
	switch strings.ToLower(name) {
	case "sessions", "agents", "trust", "recovery":
		return true
	}
	return false
}

// RuntimeAgentDirs returns candidate Loop runtime directories (clean and
// symlink-resolved) for the active config path, LOOP_AGENT_DIR, and ~/.loop.
func RuntimeAgentDirs(configPath string) []string {
	var dirs []string
	add := func(dir string) {
		if dir == "" {
			return
		}
		absDir, err := filepath.Abs(dir)
		if err != nil {
			return
		}
		cleanDir := filepath.Clean(absDir)
		dirs = append(dirs, cleanDir)
		if evalDir, evalErr := ResolveExistingAncestorSymlinks(cleanDir, cleanDir); evalErr == nil {
			dirs = append(dirs, filepath.Clean(evalDir))
		}
	}
	if configPath != "" {
		add(AgentDirectory(configPath))
	}
	if envDir := os.Getenv("LOOP_AGENT_DIR"); envDir != "" {
		add(envDir)
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		add(filepath.Join(home, ".loop"))
	}
	return dirs
}

// CheckProtectedRuntimePath rejects access to active config files, vault/key
// files, sidecars, recovery journals, lock files, and protected runtime dirs.
func CheckProtectedRuntimePath(candidate, configPath string) error {
	cleanCandidate := filepath.Clean(candidate)
	if configPath != "" {
		if absConfig, err := filepath.Abs(configPath); err == nil {
			cleanConfig := filepath.Clean(absConfig)
			if evalCfg, evalErr := ResolveExistingAncestorSymlinks(cleanConfig, cleanConfig); evalErr == nil {
				if SamePath(cleanCandidate, evalCfg) || SamePath(cleanCandidate, evalCfg+".lock") {
					return fmt.Errorf("security violation: accessing the active configuration file is not allowed")
				}
			}
			if SamePath(cleanCandidate, cleanConfig) || SamePath(cleanCandidate, cleanConfig+".lock") {
				return fmt.Errorf("security violation: accessing the active configuration file is not allowed")
			}
		}
	}

	for _, dir := range RuntimeAgentDirs(configPath) {
		if !WithinRoot(dir, cleanCandidate) {
			continue
		}
		top := firstSubpathSegment(dir, cleanCandidate)
		if strings.EqualFold(top, "sessions") {
			return fmt.Errorf("security violation: accessing session database files is not allowed")
		}
		if isProtectedRuntimeDirName(top) {
			return fmt.Errorf("security violation: accessing runtime security or agent state is not allowed")
		}
		if IsProtectedRuntimeName(top) {
			return fmt.Errorf("security violation: accessing runtime credentials or configuration is not allowed")
		}
	}

	// Guard project-local or nested .loop directories as well (e.g. workspace/.loop/pqc.vault.json).
	parts := strings.Split(filepath.ToSlash(cleanCandidate), "/")
	for i, part := range parts {
		if !strings.EqualFold(part, ".loop") || i+1 >= len(parts) {
			continue
		}
		next := parts[i+1]
		if isProtectedRuntimeDirName(next) || IsProtectedRuntimeName(next) {
			return fmt.Errorf("security violation: accessing protected .loop runtime data is not allowed")
		}
	}
	return nil
}
