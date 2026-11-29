package resources

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"loop/pkg/config"
	"loop/pkg/packages"
	"loop/pkg/process"
)

type Hook struct {
	Event     string
	Path      string
	Directory string
}

type PackageResources struct {
	Providers  map[string]config.ProviderConfig
	Skills     []string
	Prompts    []string
	Plugins    []string
	Extensions []string
	Hooks      []Hook
}

// LoadPackagesContext lets session construction and reload stop between packages.
func LoadPackagesContext(ctx context.Context, directories ...string) (PackageResources, error) {
	resources := PackageResources{Providers: make(map[string]config.ProviderConfig)}
	seen := make(map[string]bool, len(directories))
	if err := ctx.Err(); err != nil {
		return resources, err
	}
	for _, directory := range directories {
		if err := ctx.Err(); err != nil {
			return resources, err
		}
		key, err := filepath.Abs(directory)
		if err != nil {
			return resources, err
		}
		if resolved, err := filepath.EvalSymlinks(key); err == nil {
			key = resolved
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		installed, err := (packages.Manager{Directory: directory}).List()
		if err != nil {
			return resources, err
		}
		for _, entry := range installed {
			pkgDir := entry.Directory
			if pkgDir != "" && !filepath.IsAbs(pkgDir) {
				baseName := filepath.Base(key)
				if pkgDir == baseName || strings.HasPrefix(pkgDir, baseName+string(filepath.Separator)) {
					pkgDir = filepath.Join(filepath.Dir(key), pkgDir)
				} else {
					pkgDir = filepath.Join(key, pkgDir)
				}
			}
			manifest, err := packages.ReadManifestContext(ctx, pkgDir)
			if err != nil {
				return resources, fmt.Errorf("package %s: %w", entry.Name, err)
			}
			for name, profile := range manifest.Providers {
				if _, exists := resources.Providers[name]; exists {
					return resources, fmt.Errorf("duplicate package provider %s", name)
				}
				resources.Providers[name] = profile
			}
			resources.Skills = append(resources.Skills, manifest.Skills...)
			resources.Prompts = append(resources.Prompts, manifest.Prompts...)
			resources.Plugins = append(resources.Plugins, manifest.Plugins...)
			resources.Extensions = append(resources.Extensions, manifest.Extensions...)
			for event, resolved := range manifest.Hooks {
				resources.Hooks = append(resources.Hooks, Hook{Event: event, Path: resolved, Directory: pkgDir})
			}
		}
	}
	return resources, ctx.Err()
}

type HookResult struct {
	Block    bool            `json:"block"`
	Reason   string          `json:"reason"`
	Prompt   *string         `json:"prompt"`
	Messages json.RawMessage `json:"messages"`
}

func RunHook(ctx context.Context, hook Hook, event any) (HookResult, error) {
	if err := ctx.Err(); err != nil {
		return HookResult{}, err
	}
	data, err := json.Marshal(event)
	if err != nil {
		return HookResult{}, err
	}
	result, err := process.Run(ctx, process.Options{Executable: hook.Path, Directory: hook.Directory, Input: bytes.NewReader(data), Timeout: 15 * time.Second, Environment: process.FilteredEnv(nil)})
	if err != nil {
		if details := strings.TrimSpace(result.Stderr); details != "" {
			return HookResult{}, fmt.Errorf("extension %s failed: %w (details: %s)", filepath.Base(hook.Path), err, details)
		}
		return HookResult{}, fmt.Errorf("extension %s failed: %w", filepath.Base(hook.Path), err)
	}
	var response *HookResult
	if strings.TrimSpace(result.Stdout) != "" {
		if err := json.Unmarshal([]byte(result.Stdout), &response); err != nil {
			return HookResult{}, fmt.Errorf("extension %s returned invalid JSON: %w", filepath.Base(hook.Path), err)
		}
		if response == nil {
			return HookResult{}, fmt.Errorf("extension %s must return a JSON object", filepath.Base(hook.Path))
		}
		return *response, nil
	}
	return HookResult{}, nil
}
