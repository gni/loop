package agent

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gni/loop/pkg/agent/tool"
	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/resources"
)

// resolvePathWithAncestors resolves symlinks for path, walking up to the deepest
// existing ancestor when trailing components do not yet exist. Dangling symlinks
// fail closed so an untrusted symlink cannot bypass workspace trust checks.
func resolvePathWithAncestors(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	cur := abs
	var tail []string
	for {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			if len(tail) == 0 {
				return resolved, nil
			}
			slices.Reverse(tail)
			parts := append([]string{resolved}, tail...)
			return filepath.Clean(filepath.Join(parts...)), nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		if _, lstatErr := os.Lstat(cur); !errors.Is(lstatErr, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", err
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

// Filter before discovery so an untrusted resource cannot claim a name
// ahead of a configured resource. Check both the path and its destination.
func (a *Agent) allowedResourceDirs(cfg *config.Config, dirs []string) []string {
	trusted := cfg != nil && cfg.ProjectResources
	hasWorkspace := strings.TrimSpace(a.WorkspaceRoot) != ""
	var absRoot, root string
	if !trusted && hasWorkspace {
		var err error
		absRoot, err = filepath.Abs(a.WorkspaceRoot)
		if err != nil {
			return nil
		}
		root, err = resolvePathWithAncestors(absRoot)
		if err != nil {
			return nil
		}
	}
	seen := make(map[string]bool, len(dirs))
	var allowed []string
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		dir = filepath.Clean(dir)
		if seen[dir] {
			continue
		}
		seen[dir] = true
		if !trusted && hasWorkspace {
			abs, err := filepath.Abs(dir)
			if err != nil || withinRoot(absRoot, abs) {
				continue
			}
			resolved, err := resolvePathWithAncestors(abs)
			if err != nil || withinRoot(root, resolved) {
				continue
			}
		}
		allowed = append(allowed, dir)
	}
	return allowed
}

func (a *Agent) pluginDirsForConfig(cfg *config.Config) []string {
	dirs := tool.PluginSearchDirs(a.WorkspaceRoot)
	if cfg != nil {
		dirs = append(dirs, cfg.PluginDirectories...)
	}
	return a.allowedResourceDirs(cfg, dirs)
}

// PromptDirectories keeps data-only Markdown templates separate from executable
// extensions. Workspace templates require project trust in every interface.
func (a *Agent) PromptDirectories() []string {
	if a == nil {
		return resources.PromptDirectories(resources.AgentDirectory(""), "", false, nil)
	}
	a.LLMProviderMu.RLock()
	cfg, configPath := a.Config, a.ConfigPath
	a.LLMProviderMu.RUnlock()
	var extra []string
	if cfg != nil {
		extra = cfg.PromptDirectories
	}
	dirs := resources.PromptDirectories(resources.AgentDirectory(configPath), a.WorkspaceRoot, cfg != nil && cfg.ProjectResources, extra)
	return a.allowedResourceDirs(cfg, dirs)
}

// ExtensionCommands applies the same configuration and workspace trust rules
// to the terminal menu, slash commands, and the headless runtime.
func (a *Agent) ExtensionCommands() []resources.Command {
	if a == nil {
		return nil
	}
	a.LLMProviderMu.RLock()
	cfg := a.Config
	a.LLMProviderMu.RUnlock()
	if cfg == nil || !cfg.LocalPlugins {
		return nil
	}
	directories := append(tool.ExtensionSearchDirs(a.WorkspaceRoot), cfg.ExtensionDirectories...)
	return resources.Commands(a.allowedResourceDirs(cfg, directories))
}

func (a *Agent) ExtensionTimeout() time.Duration {
	a.LLMProviderMu.RLock()
	defer a.LLMProviderMu.RUnlock()
	if a.Config != nil && a.Config.ExtensionTimeout > 0 {
		return time.Duration(a.Config.ExtensionTimeout) * time.Second
	}
	return 15 * time.Second
}
