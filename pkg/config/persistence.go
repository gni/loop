package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"loop/pkg/crypt"
	"loop/pkg/storage"
)

func encodeMCPFile(servers map[string]MCPServerConfig) ([]byte, error) {
	if servers == nil {
		servers = make(map[string]MCPServerConfig)
	}
	data, err := json.MarshalIndent(servers, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode MCP configuration: %w", err)
	}
	return data, nil
}

func saveMCPFile(ctx context.Context, dir string, servers map[string]MCPServerConfig) error {
	data, err := encodeMCPFile(servers)
	if err != nil {
		return err
	}
	data, _, err = crypt.SealIfActive(dir, "file:mcp.json", data)
	if err != nil {
		return fmt.Errorf("seal MCP configuration: %w", err)
	}
	return writeInitialConfigFile(ctx, filepath.Join(dir, "mcp.json"), data)
}

func encodeProvidersFile(active string, providers map[string]ProviderConfig) ([]byte, error) {
	clean := make(map[string]ProviderConfig, len(providers))
	for name, p := range providers {
		p.Name = ""
		if p.APIKey != "" {
			if _, isEnv := parseEnvVarKey(p.APIKey); !isEnv {
				p.APIKey = ""
			}
		}
		clean[name] = p
	}
	data, err := json.MarshalIndent(ProvidersFile{Active: active, ActiveProvider: active, Providers: clean}, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode provider configuration: %w", err)
	}
	return data, nil
}

func saveProvidersFile(ctx context.Context, dir, active string, providers map[string]ProviderConfig) error {
	if err := syncProviderAuthFile(ctx, dir, providers); err != nil {
		return err
	}
	data, err := encodeProvidersFile(active, providers)
	if err != nil {
		return err
	}
	data, _, err = crypt.SealIfActive(dir, "file:providers.json", data)
	if err != nil {
		return fmt.Errorf("seal provider configuration: %w", err)
	}
	return writeInitialConfigFile(ctx, filepath.Join(dir, "providers.json"), data)
}

func writePrivateConfigFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}
	f, err := os.CreateTemp(dir, ".loop-config-*")
	if err != nil {
		return fmt.Errorf("create temporary config file: %w", err)
	}
	defer os.Remove(f.Name())
	if err := f.Chmod(0600); err != nil {
		f.Close()
		return fmt.Errorf("set private config permissions: %w", err)
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return fmt.Errorf("write config: %w", err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return fmt.Errorf("sync config: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close config: %w", err)
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return fmt.Errorf("replace config: %w", err)
	}
	return nil
}

func populateProviderNames(providers map[string]ProviderConfig) {
	for name, p := range providers {
		if p.Name == "" {
			p.Name = name
			providers[name] = p
		}
	}
}

// LoadConfigContext allows cancellation while waiting for configuration storage.
func LoadConfigContext(ctx context.Context, path string) (*Config, error) {
	if path == "" {
		path = DefaultConfigPath()
	}
	cfg, _, err := loadConfigWithRaw(ctx, path)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func loadConfigWithRaw(ctx context.Context, path string) (*Config, []byte, error) {
	if !validConfigMainName(filepath.Base(path)) {
		return nil, nil, fmt.Errorf("global config path conflicts with reserved file %s", filepath.Base(path))
	}
	snapshot, err := readConfigSnapshot(ctx, path)
	if err != nil {
		return nil, nil, err
	}
	if os.IsNotExist(snapshot.settings.err) {
		conf := DefaultConfig()

		if len(embeddedDefaultProviders) > 0 {
			var provFile ProvidersFile
			if err := json.Unmarshal(embeddedDefaultProviders, &provFile); err == nil && provFile.Providers != nil {
				conf.Providers = provFile.Providers
				if provFile.ActiveProvider != "" {
					conf.ActiveProvider = provFile.ActiveProvider
				}
			}
		}

		if len(embeddedDefaultMCP) > 0 {
			var mcpMap map[string]MCPServerConfig
			if err := json.Unmarshal(embeddedDefaultMCP, &mcpMap); err == nil && mcpMap != nil {
				conf.MCPServers = mcpMap
			}
		}

		if err := restoreConfigSidecars(snapshot, filepath.Dir(path), conf); err != nil {
			return nil, nil, err
		}
		if err := hydrateProviderAuthKeys(ctx, filepath.Dir(path), conf.Providers); err != nil {
			return nil, nil, err
		}

		conf.applyDefaults()
		conf.ensureDefaultProvider()
		if err := conf.SyncActiveProvider(); err != nil {
			return nil, nil, err
		}
		if err := saveConfig(ctx, path, conf, true); err != nil {
			if errors.Is(err, errConfigExists) {
				return loadConfigWithRaw(ctx, path)
			}
			return nil, nil, err
		}
		if err := applyTimeoutEnvironment(conf); err != nil {
			return nil, nil, err
		}
		return conf, nil, nil
	}

	data, err := snapshot.settings.data, snapshot.settings.err
	if err != nil {
		return nil, nil, fmt.Errorf("failed to read config file: %w", err)
	}

	cfg := DefaultConfig()
	applyLegacyDefaults(data, cfg)
	if err := json.Unmarshal(data, cfg); err != nil {
		return nil, nil, fmt.Errorf("failed to parse config JSON: %w", err)
	}
	cfg.applyDefaults()

	dir := filepath.Dir(path)
	mcpPath := filepath.Join(dir, "mcp.json")
	if mcpData, err := snapshot.mcp.data, snapshot.mcp.err; err == nil {
		if err := decodeMCPFile(mcpData, mcpPath, cfg); err != nil {
			return nil, nil, err
		}
	} else if !os.IsNotExist(err) {
		return nil, nil, fmt.Errorf("read %s: %w", mcpPath, err)
	} else if len(cfg.MCPServers) > 0 {
		if err := saveMCPFile(ctx, dir, cfg.MCPServers); err != nil {
			return nil, nil, err
		}
	}

	providersPath := filepath.Join(dir, "providers.json")
	if provData, err := snapshot.providers.data, snapshot.providers.err; err == nil {
		if err := decodeProvidersFile(provData, providersPath, cfg); err != nil {
			return nil, nil, err
		}
	} else if !os.IsNotExist(err) {
		return nil, nil, fmt.Errorf("read %s: %w", providersPath, err)
	} else if len(cfg.Providers) > 0 {
		if err := saveProvidersFile(ctx, dir, cfg.ActiveProvider, cfg.Providers); err != nil {
			return nil, nil, err
		}
	} else if cfg.Endpoint != "" {
		providerName := cfg.ActiveProvider
		if providerName == "" {
			providerName = "default"
			cfg.ActiveProvider = "default"
		}
		cfg.Providers[providerName] = cfg.defaultProviderProfile(providerName)
		if err := saveProvidersFile(ctx, dir, cfg.ActiveProvider, cfg.Providers); err != nil {
			return nil, nil, err
		}
	}

	if err := hydrateProviderAuthKeys(ctx, dir, cfg.Providers); err != nil {
		return nil, nil, err
	}
	if err := cfg.ActivateProvider(cfg.ActiveProvider); err != nil {
		return nil, nil, err
	}
	cfg.NormalizeSafety()
	if err := applyTimeoutEnvironment(cfg); err != nil {
		return nil, nil, err
	}

	return cfg, data, nil
}

// DefaultConfigPath returns the canonical path to the default user configuration file.
func DefaultConfigPath() string {
	if dir := os.Getenv("LOOP_AGENT_DIR"); dir != "" {
		return filepath.Join(dir, "config.json")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".loop", "config.json")
	}
	return filepath.Join(os.TempDir(), "loop-config", "config.json")
}

// SaveConfigContext cancels lock acquisition before a save starts. Once a
// journal is prepared, commit or recovery runs to a consistent boundary.
func SaveConfigContext(ctx context.Context, path string, cfg *Config) error {
	return saveConfig(ctx, path, cfg, false)
}

func saveConfig(ctx context.Context, path string, cfg *Config, createOnly bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if cfg == nil {
		return fmt.Errorf("config is nil")
	}
	if err := cfg.ValidateSettings(); err != nil {
		return err
	}

	copy, err := Clone(cfg)
	if err != nil {
		return err
	}
	cfg = copy
	cfg.NormalizeSafety()
	if path == "" {
		path = DefaultConfigPath()
	}
	if cfg.ProjectPath != "" && sameConfigPath(path, cfg.ProjectPath) {
		return saveProjectConfig(ctx, cfg)
	}
	base := filepath.Base(path)
	if !validConfigMainName(base) {
		return fmt.Errorf("global config path conflicts with reserved file %s", base)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("failed to create config directory: %w", err)
	}

	cfg.UpdateActiveProvider()
	cfg.ensureDefaultProvider()

	savedMCP := cfg.MCPServers
	savedProviders := cfg.Providers
	savedAPIKey := cfg.APIKey
	cfg.MCPServers = nil
	cfg.Providers = nil

	if _, env := parseEnvVarKey(cfg.APIKey); !env {
		cfg.APIKey = ""
	}
	if profile, ok := savedProviders[cfg.ActiveProvider]; ok {
		if _, env := parseEnvVarKey(profile.APIKey); env {
			cfg.APIKey = profile.APIKey
		}
	}
	data, err := json.MarshalIndent(cfg, "", "  ")

	cfg.MCPServers = savedMCP
	cfg.Providers = savedProviders
	cfg.APIKey = savedAPIKey

	if err != nil {
		return fmt.Errorf("failed to marshal config: %w", err)
	}
	if err := syncProviderAuthFile(ctx, dir, cfg.Providers); err != nil {
		return err
	}
	mcpData, err := encodeMCPFile(cfg.MCPServers)
	if err != nil {
		return err
	}
	mcpData, _, err = crypt.SealIfActive(dir, "file:mcp.json", mcpData)
	if err != nil {
		return fmt.Errorf("seal MCP configuration: %w", err)
	}
	providerData, err := encodeProvidersFile(cfg.ActiveProvider, cfg.Providers)
	if err != nil {
		return err
	}
	providerData, _, err = crypt.SealIfActive(dir, "file:providers.json", providerData)
	if err != nil {
		return fmt.Errorf("seal provider configuration: %w", err)
	}
	return writeConfigBundle(ctx, []configFileUpdate{
		{path: path, data: data},
		{path: filepath.Join(dir, "mcp.json"), data: mcpData},
		{path: filepath.Join(dir, "providers.json"), data: providerData},
	}, createOnly)
}

func WritePrivateFile(path string, data []byte) error {
	if err := writePrivateConfigFile(path, data); err != nil {
		return err
	}
	return storage.SyncDirectory(filepath.Dir(path))
}
