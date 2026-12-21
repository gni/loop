package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gni/loop/pkg/domain/evidence"
	domaintool "github.com/gni/loop/pkg/domain/tool"
	"github.com/gni/loop/pkg/process"
	"github.com/gni/loop/pkg/storage"
)

const (
	maxPluginOutputBytes     = 1 << 20
	maxPluginErrorBytes      = 32 << 10
	maxPluginDescriptorBytes = 64 << 10
)

type pluginTool struct {
	path string
	def  Tool
}

func (p *pluginTool) Name() string {
	return p.def.Function.Name
}

func (p *pluginTool) Definition() Tool {
	return p.def
}

func (p *pluginTool) Execute(ctx AgentContext, arguments string) (string, error) {
	result, err := p.ExecuteResult(ctx, arguments)
	return result.Output, err
}

func (p *pluginTool) ExecuteResult(ctx AgentContext, arguments string) (result ToolResult, runErr error) {
	result.Evidence = &evidence.Record{Kind: "plugin", Target: p.Name(), Outcome: evidence.NotExecuted}
	defer func() { result.IsError = runErr != nil }()
	gate, ok := ctx.(domaintool.ShellExecutionGate)
	if !ok || !gate.IsShellExecutionAllowed() {
		return result, fmt.Errorf("executable plugins require a trusted workspace")
	}
	absPath, err := filepath.Abs(p.path)
	if err != nil {
		return result, fmt.Errorf("invalid plugin path: %w", err)
	}

	info, err := os.Stat(absPath)
	if err != nil {
		return result, fmt.Errorf("plugin file error: %w", err)
	}
	if info.IsDir() {
		return result, fmt.Errorf("plugin path is a directory")
	}

	parent := context.Background()
	if ctx != nil && ctx.Context() != nil {
		parent = ctx.Context()
	}
	var extraEnv map[string]string
	if provider, ok := ctx.(domaintool.ExecutionEnvironment); ok {
		extraEnv = provider.GetExecutionEnv()
	}
	environment := process.FilteredEnv(extraEnv)
	observed, err := process.Run(parent, process.Options{Executable: absPath, Directory: ctx.GetWorkspaceRoot(), Environment: environment, Input: strings.NewReader(arguments), Timeout: 10 * time.Second, OutputLimit: maxPluginOutputBytes, ErrorLimit: maxPluginErrorBytes})
	result.Output = observed.Stdout
	result.Evidence.ExitCode = observed.ExitCode
	if observed.Started {
		result.Evidence.Outcome = evidence.Unknown
	}
	if observed.ExitCode != nil {
		result.Evidence.Outcome = evidence.Succeeded
		if *observed.ExitCode != 0 {
			result.Evidence.Outcome = evidence.Failed
		}
	}
	if err != nil {
		if observed.ExitCode != nil && *observed.ExitCode == 0 {
			return result, fmt.Errorf("plugin completed with exit code 0, but capturing its output failed; effects may already be applied: %w", err)
		}
		if details := strings.TrimSpace(observed.Stderr); details != "" {
			return result, fmt.Errorf("plugin execution failed: %w (details: %s)", err, details)
		}
		return result, fmt.Errorf("plugin execution failed: %w", err)
	}
	return result, nil
}

func dedupeExistingDirs(candidates []string) []string {
	seen := make(map[string]bool, len(candidates))
	var dirs []string
	for _, c := range candidates {
		if c == "" {
			continue
		}
		abs, err := filepath.Abs(c)
		if err != nil || seen[abs] {
			continue
		}
		seen[abs] = true
		if fi, err := os.Stat(abs); err == nil && fi.IsDir() {
			dirs = append(dirs, abs)
		}
	}
	return dirs
}

func addonSearchDirs(workspaceRoot, kind string, workspaceFirst bool) []string {
	var workspaceDirs, homeDirs []string
	if workspaceRoot != "" {
		workspaceDirs = []string{
			filepath.Join(workspaceRoot, ".loop", kind),
			filepath.Join(workspaceRoot, kind),
			filepath.Join(workspaceRoot, "addons", kind),
			filepath.Join(workspaceRoot, "addons"),
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		homeDirs = []string{
			filepath.Join(home, ".loop", kind),
			filepath.Join(home, ".loop", "addons", kind),
			filepath.Join(home, ".loop", "addons"),
		}
	}
	if workspaceFirst {
		return dedupeExistingDirs(append(workspaceDirs, homeDirs...))
	}
	return dedupeExistingDirs(append(homeDirs, workspaceDirs...))
}

func PluginSearchDirs(workspaceRoot string) []string {
	return addonSearchDirs(workspaceRoot, "plugins", true)
}

func ExtensionSearchDirs(workspaceRoot string) []string {
	return addonSearchDirs(workspaceRoot, "extensions", false)
}

func HasPluginDescriptor(pluginPath string) (string, bool) {
	jsonPath1 := pluginPath + ".json"
	if _, err := os.Stat(jsonPath1); err == nil {
		return jsonPath1, true
	}
	baseWithoutExt := strings.TrimSuffix(pluginPath, filepath.Ext(pluginPath))
	jsonPath2 := baseWithoutExt + ".json"
	if _, err := os.Stat(jsonPath2); err == nil {
		return jsonPath2, true
	}
	return "", false
}

func RegisterPluginsContext(ctx context.Context, registry *ToolRegistry, dir string) error {
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		return nil
	}

	absDir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(absDir)
	if err != nil {
		return err
	}
	defer root.Close()

	entries, err := os.ReadDir(absDir)
	if err != nil {
		return err
	}

	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("plugin registration interrupted: %w", err)
		}
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 || filepath.Ext(entry.Name()) == ".json" {
			continue
		}

		name := entry.Name()
		pluginPath := filepath.Join(absDir, name)
		info, err := root.Lstat(name)
		if err != nil || !info.Mode().IsRegular() || info.Mode()&0111 == 0 {
			continue
		}

		var jsonBytes []byte
		for _, descName := range []string{name + ".json", strings.TrimSuffix(name, filepath.Ext(name)) + ".json"} {
			descInfo, statErr := root.Lstat(descName)
			if statErr != nil || !descInfo.Mode().IsRegular() || descInfo.Size() > maxPluginDescriptorBytes {
				continue
			}
			f, openErr := root.Open(descName)
			if openErr != nil {
				continue
			}
			data, readErr := io.ReadAll(io.LimitReader(storage.NewContextReader(ctx, f), maxPluginDescriptorBytes+1))
			_ = f.Close()
			if readErr == nil && len(data) <= maxPluginDescriptorBytes {
				jsonBytes = data
				break
			}
		}

		if len(jsonBytes) == 0 {
			continue
		}

		var functionDef FunctionDefinition
		if err := json.Unmarshal(jsonBytes, &functionDef); err != nil {
			return fmt.Errorf("parse plugin descriptor for %s: %w", pluginPath, err)
		}
		if functionDef.Name == "" {
			return fmt.Errorf("plugin descriptor for %s has no name", pluginPath)
		}

		if !strings.HasPrefix(functionDef.Name, "plugin__") {
			functionDef.Name = "plugin__" + functionDef.Name
		}

		if !IsSafeIdentifier(functionDef.Name) {
			return fmt.Errorf("invalid plugin name %q in %s", functionDef.Name, pluginPath)
		}

		if _, exists := registry.Lookup(functionDef.Name); exists {
			return fmt.Errorf("duplicate plugin tool %s in %s", functionDef.Name, pluginPath)
		}
		registry.Register(&pluginTool{
			path: pluginPath,
			def: Tool{
				Type:     "function",
				Function: functionDef,
			},
		})
	}

	return nil
}
