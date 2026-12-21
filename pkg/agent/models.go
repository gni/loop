package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gni/loop/pkg/auth"
	"github.com/gni/loop/pkg/config"
	"github.com/gni/loop/pkg/db"
	"github.com/gni/loop/pkg/domain/message"
	"github.com/gni/loop/pkg/domain/model"
	"github.com/gni/loop/pkg/resources"
	transporthttp "github.com/gni/loop/pkg/transport/http"
)

// DiscoverModels queries provider metadata without constructing a session,
// loading project resources or starting executable integrations.
func DiscoverModels(ctx context.Context, cfg *config.Config, configPath string) ([]model.Model, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if cfg == nil {
		return nil, fmt.Errorf("provider configuration unavailable")
	}
	tlsConfig, err := config.GetTLSConfig(cfg)
	if err != nil {
		return nil, err
	}
	client, err := transporthttp.NewClient(transporthttp.ClientOptions{TLSConfig: tlsConfig})
	if err != nil {
		return nil, err
	}
	defer client.CloseIdleConnections()
	a := &Agent{Config: cfg, ConfigPath: configPath, Credentials: auth.NewStore(filepath.Join(resources.AgentDirectory(configPath), "auth.json"))}
	a.HTTPClient = client
	return a.DiscoverModels(ctx)
}

// sessionModelsState holds opt-in remote model discovery results scoped to
// the current interactive session and active provider endpoint.
type sessionModelsState struct {
	sessionModelsMu       sync.RWMutex
	sessionModels         []model.Model
	sessionModelsProvider string
	sessionModelsEndpoint string
}

// FindSessionModels queries the active remote API for available models on
// explicit user request (/model find) and stores them for the current session.
// Discovery is strictly opt-in and is never invoked automatically.
func (a *Agent) FindSessionModels(ctx context.Context) ([]model.Model, error) {
	if a == nil {
		return nil, fmt.Errorf("agent is unavailable")
	}
	remote, cfg, err := a.fetchRemoteModels(ctx)
	if err != nil {
		return nil, err
	}
	sort.Slice(remote, func(i, j int) bool {
		return strings.ToLower(remote[i].ID) < strings.ToLower(remote[j].ID)
	})
	a.SetSessionModels(cfg.ActiveProvider, cfg.Endpoint, remote)
	out := make([]model.Model, len(remote))
	for i, m := range remote {
		m.Input = slices.Clone(m.Input)
		out[i] = m
	}
	return out, nil
}

// SetSessionModels stores discovered models for the given provider and endpoint.
func (a *Agent) SetSessionModels(provider, endpoint string, models []model.Model) {
	if a == nil {
		return
	}
	copied := make([]model.Model, len(models))
	for i, m := range models {
		m.Input = slices.Clone(m.Input)
		copied[i] = m
	}
	a.sessionModelsMu.Lock()
	a.sessionModels = copied
	a.sessionModelsProvider = provider
	a.sessionModelsEndpoint = endpoint
	a.sessionModelsMu.Unlock()
}

// ClearSessionModels clears any opt-in discovered models cached for the session.
func (a *Agent) ClearSessionModels() {
	if a == nil {
		return
	}
	a.sessionModelsMu.Lock()
	a.sessionModels = nil
	a.sessionModelsProvider = ""
	a.sessionModelsEndpoint = ""
	a.sessionModelsMu.Unlock()
}

// SessionModels returns models discovered via /model find for the currently
// active provider and endpoint, or nil if /model find has not been run.
func (a *Agent) SessionModels() []model.Model {
	if a == nil {
		return nil
	}
	a.LLMProviderMu.RLock()
	var activeProvider, endpoint string
	if a.Config != nil {
		activeProvider = a.Config.ActiveProvider
		endpoint = a.Config.Endpoint
	}
	a.LLMProviderMu.RUnlock()
	return a.SessionModelsFor(activeProvider, endpoint)
}

// SessionModelsFor returns discovered session models scoped to the given
// provider and endpoint without acquiring LLMProviderMu, making it safe to
// invoke while LLMProviderMu is already held.
func (a *Agent) SessionModelsFor(activeProvider, endpoint string) []model.Model {
	if a == nil {
		return nil
	}
	a.sessionModelsMu.RLock()
	defer a.sessionModelsMu.RUnlock()
	if len(a.sessionModels) == 0 || a.sessionModelsProvider != activeProvider || a.sessionModelsEndpoint != endpoint {
		return nil
	}
	out := make([]model.Model, len(a.sessionModels))
	for i, m := range a.sessionModels {
		m.Input = slices.Clone(m.Input)
		out[i] = m
	}
	return out
}

// FindSessionModel looks up a discovered session model by exact or case-insensitive ID.
func (a *Agent) FindSessionModel(id string) (model.Model, bool) {
	target := strings.TrimSpace(id)
	if target == "" {
		return model.Model{}, false
	}
	models := a.SessionModels()
	for _, m := range models {
		if m.ID == target {
			return m, true
		}
	}
	for _, m := range models {
		if strings.EqualFold(m.ID, target) {
			return m, true
		}
	}
	return model.Model{}, false
}

func (p *OpenAICompatibleProvider) selectedModel() model.Model {
	if p == nil || p.Config == nil {
		return model.Model{}
	}
	selected := model.Model{ID: p.Config.Model, Provider: p.Config.ActiveProvider}
	hasConfigured := false
	if entry, err := model.Resolve(p.Config.Models(), p.Config.ActiveProvider, p.Config.Model); err == nil {
		selected = entry
		hasConfigured = true
	}
	if p.SessionModels != nil {
		resolvedID := p.Config.ResolveModelAlias(p.Config.Model)
		for _, discovered := range p.SessionModels(p.Config.ActiveProvider, p.Config.Endpoint) {
			if discovered.Provider != p.Config.ActiveProvider {
				continue
			}
			if discovered.ID != p.Config.Model && discovered.ID != resolvedID &&
				!strings.EqualFold(discovered.ID, p.Config.Model) && !strings.EqualFold(discovered.ID, resolvedID) {
				continue
			}
			if !hasConfigured {
				return discovered
			}
			if selected.API == "" {
				selected.API = discovered.API
			}
			if selected.ContextWindow <= 0 {
				selected.ContextWindow = discovered.ContextWindow
			}
			if selected.MaxOutput <= 0 {
				selected.MaxOutput = discovered.MaxOutput
			}
			if len(selected.Input) == 0 {
				selected.Input = slices.Clone(discovered.Input)
			}
			if len(selected.Reasoning) == 0 {
				selected.Reasoning = slices.Clone(discovered.Reasoning)
			}
			break
		}
	}
	return selected
}

func (p *OpenAICompatibleProvider) stripUnsupportedImages(ctx context.Context, messages []db.Message) []db.Message {
	if p == nil || p.Config == nil {
		return messages
	}
	hasImage := false
	for _, msg := range messages {
		for _, block := range msg.ContentBlocks {
			if block.Type == "image" {
				hasImage = true
				break
			}
		}
		if hasImage {
			break
		}
	}
	if !hasImage {
		return messages
	}
	selected := p.selectedModel()
	unsupported := false
	if len(selected.Input) > 0 {
		unsupported = !selected.Supports("image")
	} else {
		if ctx != nil && !p.ThinkingProbeChecked() && (p.api() == "chat-completions" || p.api() == "responses") {
			p.ProbeServerCapabilities(ctx)
		}
		if vision, known := p.ProbedVisionSupport(); known && !vision {
			unsupported = true
		}
	}
	if !unsupported {
		return messages
	}
	placeholder := fmt.Sprintf("[image omitted: model %s does not support image input]", selected.ID)
	out := slices.Clone(messages)
	for i, msg := range out {
		msgHasImage := false
		for _, block := range msg.ContentBlocks {
			if block.Type == "image" {
				msgHasImage = true
				break
			}
		}
		if !msgHasImage {
			continue
		}
		blocks := make([]message.ContentBlock, 0, len(msg.ContentBlocks))
		addedToolNote := false
		for _, block := range msg.ContentBlocks {
			if block.Type != "image" {
				blocks = append(blocks, block)
				continue
			}
			if msg.Role == "tool" {
				if !addedToolNote {
					if msg.Content == "" {
						msg.Content = placeholder
					} else {
						msg.Content += "\n" + placeholder
					}
					addedToolNote = true
				}
				continue
			}
			blocks = append(blocks, message.ContentBlock{Type: "text", Text: placeholder})
		}
		msg.ContentBlocks = blocks
		out[i] = msg
	}
	return out
}

func (a *Agent) fetchRemoteModels(ctx context.Context) ([]model.Model, *config.Config, error) {
	if a == nil {
		return nil, nil, fmt.Errorf("provider config is nil")
	}
	a.LLMProviderMu.RLock()
	cfg, err := config.Clone(a.Config)
	client := a.HTTPClient
	a.LLMProviderMu.RUnlock()
	if err != nil {
		return nil, nil, err
	}
	profile := cfg.Providers[cfg.ActiveProvider]
	endpoint, err := transporthttp.ModelDiscoveryURL(cfg.Endpoint, profile.API)
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
	if err != nil {
		return nil, nil, transporthttp.RedactError(err)
	}
	key, err := a.resolveCredentialForConfig(ctx, cfg)
	if err != nil {
		return nil, nil, err
	}
	transporthttp.ApplyProviderAuthHeaders(request.Header, profile.API, key)
	transporthttp.ApplyProviderHeaders(request.Header, profile.Headers)
	// Custom credential headers must never follow a discovery redirect to
	// another origin. Use the configured API endpoint directly.
	requestClient := transporthttp.WithoutRedirects(client)
	response, err := requestClient.Do(request)
	if err != nil {
		return nil, nil, transporthttp.RedactError(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		errBody, readErr := io.ReadAll(io.LimitReader(response.Body, 4096))
		return nil, nil, &transporthttp.StatusError{Code: response.StatusCode, Body: string(errBody), ReadError: readErr}
	}
	var data modelCatalog
	const maxDiscoveryBytes = 4 << 20
	body, err := io.ReadAll(io.LimitReader(response.Body, maxDiscoveryBytes+1))
	if err != nil {
		return nil, nil, fmt.Errorf("read model discovery: %w", err)
	}
	if len(body) > maxDiscoveryBytes {
		return nil, nil, fmt.Errorf("model discovery exceeds 4 MiB")
	}
	if strings.TrimSpace(string(body)) == "null" {
		return nil, nil, fmt.Errorf("model discovery must return a JSON object")
	}
	if err := json.Unmarshal(body, &data); err != nil {
		return nil, nil, err
	}

	configured := make(map[string]model.Model)
	for _, entry := range cfg.Models() {
		if entry.Provider == cfg.ActiveProvider && entry.ID != "" {
			configured[entry.ID] = entry
		}
	}
	remote := make([]model.Model, 0, len(data.Data)+len(data.Models))
	seen := make(map[string]int)
	for _, entry := range append(data.Data, data.Models...) {
		id := entry.modelID()
		if id == "" {
			continue
		}
		if idx, exists := seen[id]; exists {
			if remote[idx].ContextWindow <= 0 {
				remote[idx].ContextWindow = entry.contextLimit()
			}
			if remote[idx].MaxOutput <= 0 {
				remote[idx].MaxOutput = entry.maxOutputLimit()
			}
			if len(remote[idx].Input) == 0 {
				remote[idx].Input = entry.inputModalities()
			}
			continue
		}
		discovered := model.Model{
			ID:            id,
			Provider:      cfg.ActiveProvider,
			API:           profile.API,
			ContextWindow: entry.contextLimit(),
			MaxOutput:     entry.maxOutputLimit(),
			Input:         entry.inputModalities(),
		}
		if explicit, ok := configured[id]; ok {
			// Explicit model metadata remains authoritative; fill missing fields.
			if explicit.ContextWindow <= 0 {
				explicit.ContextWindow = discovered.ContextWindow
			}
			if explicit.MaxOutput <= 0 {
				explicit.MaxOutput = discovered.MaxOutput
			}
			if len(explicit.Input) == 0 {
				explicit.Input = discovered.Input
			}
			discovered = explicit
		}
		seen[id] = len(remote)
		remote = append(remote, discovered)
	}
	return remote, cfg, nil
}

func (a *Agent) DiscoverModels(ctx context.Context) ([]model.Model, error) {
	remote, cfg, err := a.fetchRemoteModels(ctx)
	if err != nil {
		return nil, err
	}
	entries := cfg.Models()
	seen := make(map[string]int)
	for index, entry := range entries {
		if entry.Provider == cfg.ActiveProvider {
			seen[entry.ID] = index
		}
	}
	for _, discovered := range remote {
		if index, exists := seen[discovered.ID]; exists {
			entries[index] = discovered
		} else {
			seen[discovered.ID] = len(entries)
			entries = append(entries, discovered)
		}
	}
	return entries, nil
}

// Accept explicit serving limits, never training-context or tokenizer metadata.
type modelMetadata struct {
	ID               string   `json:"id"`
	Name             string   `json:"name"`
	ContextLength    int      `json:"context_length"`
	ContextWindow    int      `json:"context_window"`
	MaxContextLength int      `json:"max_context_length"`
	MaxModelLen      int      `json:"max_model_len"`
	Input            int      `json:"inputTokenLimit"`
	Output           int      `json:"outputTokenLimit"`
	MaxOutputTokens  int      `json:"max_output_tokens"`
	InputModalities  []string `json:"input_modalities"`
	TopProvider      struct {
		ContextLength       int `json:"context_length"`
		MaxCompletionTokens int `json:"max_completion_tokens"`
	} `json:"top_provider"`
	Limit struct {
		Context int `json:"context"`
		Output  int `json:"output"`
	} `json:"limit"`
	Meta struct {
		NCtx      int `json:"n_ctx"`
		LlamaSwap struct {
			MaxOutputTokens int `json:"max_output_tokens"`
		} `json:"llamaswap"`
	} `json:"meta"`
	Architecture struct {
		InputModalities []string `json:"input_modalities"`
	} `json:"architecture"`
	Modalities struct {
		Vision *bool `json:"vision"`
		Audio  *bool `json:"audio"`
	} `json:"modalities"`
}

type modelCatalog struct {
	Data   []modelMetadata `json:"data"`
	Models []modelMetadata `json:"models"`
}

func (m modelMetadata) modelID() string {
	if id := strings.TrimSpace(m.ID); id != "" {
		return id
	}
	return strings.TrimPrefix(strings.TrimSpace(m.Name), "models/")
}

func (m modelMetadata) contextLimit() int {
	return smallestContextLimit(m.ContextLength, m.ContextWindow, m.MaxContextLength, m.MaxModelLen, m.Input, m.TopProvider.ContextLength, m.Limit.Context, m.Meta.NCtx)
}

func (m modelMetadata) maxOutputLimit() int {
	return smallestContextLimit(m.Output, m.MaxOutputTokens, m.TopProvider.MaxCompletionTokens, m.Limit.Output, m.Meta.LlamaSwap.MaxOutputTokens)
}

func (m modelMetadata) inputModalities() []string {
	seen := make(map[string]bool)
	var out []string
	add := func(kind string) {
		kind = strings.ToLower(strings.TrimSpace(kind))
		if kind == "vision" {
			kind = "image"
		}
		if kind == "" || seen[kind] {
			return
		}
		seen[kind] = true
		out = append(out, kind)
	}
	for _, raw := range m.Architecture.InputModalities {
		add(raw)
	}
	for _, raw := range m.InputModalities {
		add(raw)
	}
	if m.Modalities.Vision != nil {
		add("text")
		if *m.Modalities.Vision {
			add("image")
		}
	}
	if m.Modalities.Audio != nil && *m.Modalities.Audio {
		add("text")
		add("audio")
	}
	return out
}

func (m modelMetadata) visionSupport() (supported bool, known bool) {
	if m.Modalities.Vision != nil {
		return *m.Modalities.Vision, true
	}
	modalities := m.inputModalities()
	if len(modalities) == 0 {
		return false, false
	}
	if slices.Contains(modalities, "image") {
		return true, true
	}
	return false, true
}

func smallestContextLimit(values ...int) int {
	limit := 0
	for _, value := range values {
		if value > 0 && (limit == 0 || value < limit) {
			limit = value
		}
	}
	return limit
}
