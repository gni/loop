package config

import (
	"math"
	"path/filepath"
	"testing"

	"github.com/gni/loop/pkg/domain/model"
)

func TestModelPricingCostLookupAndPersistence(t *testing.T) {
	// Input/output only must still compute cost when server reports cached_tokens.
	p := model.Pricing{Input: 2.0, Output: 10.0}
	cost := p.Cost(1_000_000, 500_000, 400_000, 0)
	if cost == nil || math.Abs(*cost-7.0) > 1e-9 {
		t.Fatalf("Pricing.Cost without cache rate = %v, want 7.0", cost)
	}

	// Explicit cache_read rate applies discount cleanly.
	cr := 0.5
	pWithCache := model.Pricing{Input: 2.0, Output: 10.0, CacheRead: &cr}
	discounted := pWithCache.Cost(1_000_000, 500_000, 400_000, 0)
	// 600k uncached * $2 + 400k cache * $0.5 + 500k out * $10 = $1.2 + $0.2 + $5.0 = $6.4
	if discounted == nil || math.Abs(*discounted-6.4) > 1e-9 {
		t.Fatalf("Pricing.Cost with cache rate = %v, want 6.4", discounted)
	}

	cfg := DefaultConfig()
	if err := cfg.SetModelPricing("gpt-4o", pWithCache); err != nil {
		t.Fatalf("SetModelPricing failed: %v", err)
	}
	if err := cfg.SetModelPricing("default", model.Pricing{Input: 1.0, Output: 2.0}); err != nil {
		t.Fatalf("SetModelPricing default failed: %v", err)
	}

	// Exact, case-insensitive, base-name, and default fallback resolution.
	if got := cfg.PricingForModel("", "openai/GPT-4O"); got == nil || got.Input != 2.0 || got.CacheRead == nil || *got.CacheRead != 0.5 {
		t.Fatalf("PricingForModel base/case match = %+v, want gpt-4o pricing", got)
	}
	if got := cfg.PricingForModel("", "unknown-model"); got == nil || got.Input != 1.0 || got.Output != 2.0 {
		t.Fatalf("PricingForModel default fallback = %+v, want default pricing", got)
	}

	// Validation rejects negative prices.
	if err := cfg.SetModelPricing("bad", model.Pricing{Input: -1, Output: 2}); err == nil {
		t.Fatalf("expected negative price to fail validation")
	}

	// Persistence round-trip.
	if err := cfg.SetValue("show_cost", "false"); err != nil {
		t.Fatalf("SetValue show_cost failed: %v", err)
	}
	if cfg.ShowCost {
		t.Fatalf("expected ShowCost=false after SetValue")
	}
	path := filepath.Join(t.TempDir(), "config.json")
	if err := SaveConfigContext(t.Context(), path, cfg); err != nil {
		t.Fatalf("SaveConfigContext failed: %v", err)
	}
	loaded, err := LoadConfigContext(t.Context(), path)
	if err != nil {
		t.Fatalf("LoadConfigContext failed: %v", err)
	}
	if loaded.ShowCost {
		t.Fatalf("expected ShowCost=false to persist across reload")
	}
	got := loaded.PricingForModel("", "gpt-4o")
	if got == nil || got.Input != 2.0 || got.Output != 10.0 || got.CacheRead == nil || *got.CacheRead != 0.5 {
		t.Fatalf("reloaded gpt-4o pricing mismatch: %+v", got)
	}
}

func TestModelPricingScopedByProviderAndColonTags(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Providers["openrouter"] = ProviderConfig{Name: "openrouter", Endpoint: "https://openrouter.ai/api/v1"}
	cfg.Providers["local"] = ProviderConfig{Name: "local", Endpoint: "http://127.0.0.1:8000/v1"}
	cfg.Providers["ollama"] = ProviderConfig{Name: "ollama", Endpoint: "http://127.0.0.1:11434/v1"}

	// Same model name on two different providers + Ollama colon tag.
	_ = cfg.SetModelPricing("openrouter:Qwen/Qwen2.5-Coder-32B", model.Pricing{Input: 0.8, Output: 1.2})
	_ = cfg.SetModelPricing("local:Qwen/Qwen2.5-Coder-32B", model.Pricing{Input: 0, Output: 0})
	_ = cfg.SetModelPricing("ollama:qwen2.5-coder:32b", model.Pricing{Input: 0, Output: 0})
	_ = cfg.SetModelPricing("openrouter:qwen2.5-coder:32b", model.Pricing{Input: 0.5, Output: 0.9})
	_ = cfg.SetModelPricing("local:default", model.Pricing{Input: 0, Output: 0})
	_ = cfg.SetModelPricing("gpt-4o", model.Pricing{Input: 2.5, Output: 10.0})

	if got := cfg.PricingForModel("openrouter", "Qwen/Qwen2.5-Coder-32B"); got == nil || got.Input != 0.8 || got.Output != 1.2 {
		t.Fatalf("openrouter Qwen pricing = %+v, want 0.8/1.2", got)
	}
	if got := cfg.PricingForModel("local", "Qwen/Qwen2.5-Coder-32B"); got == nil || got.Input != 0 || got.Output != 0 {
		t.Fatalf("local Qwen pricing = %+v, want 0/0", got)
	}
	// Ollama colon-tagged model resolves cleanly per provider.
	if got := cfg.PricingForModel("ollama", "qwen2.5-coder:32b"); got == nil || got.Input != 0 {
		t.Fatalf("ollama qwen2.5-coder:32b pricing = %+v, want 0/0", got)
	}
	if got := cfg.PricingForModel("openrouter", "qwen2.5-coder:32b"); got == nil || got.Input != 0.5 || got.Output != 0.9 {
		t.Fatalf("openrouter qwen2.5-coder:32b pricing = %+v, want 0.5/0.9", got)
	}
	// local:default takes priority over global gpt-4o when running on local.
	if got := cfg.PricingForModel("local", "gpt-4o"); got == nil || got.Input != 0 || got.Output != 0 {
		t.Fatalf("local:default should override global gpt-4o on local, got %+v", got)
	}
	// Another provider without provider:default falls back to global gpt-4o.
	if got := cfg.PricingForModel("openrouter", "gpt-4o"); got == nil || got.Input != 2.5 || got.Output != 10.0 {
		t.Fatalf("openrouter gpt-4o should fall back to global 2.5/10, got %+v", got)
	}
	// Provider-scoped key for openrouter must never leak to ollama.
	_ = cfg.SetModelPricing("openrouter:llama3.1:8b", model.Pricing{Input: 0.4, Output: 0.4})
	if got := cfg.PricingForModel("ollama", "llama3.1:8b"); got != nil {
		t.Fatalf("openrouter:llama3.1:8b leaked to ollama: %+v", got)
	}

	// Custom currency normalization, parsing, and formatting.
	if got := NormalizeCurrency("eur"); got != "€" {
		t.Fatalf("NormalizeCurrency(eur) = %q, want €", got)
	}
	if got := NormalizeCurrency("usd"); got != "$" {
		t.Fatalf("NormalizeCurrency(usd) = %q, want $", got)
	}
	if got := NormalizeCurrency("CHF"); got != "CHF" {
		t.Fatalf("NormalizeCurrency(CHF) = %q, want CHF", got)
	}
	if got := FormatMoney("eur", 0.042, 4); got != "€0,0420" {
		t.Fatalf("FormatMoney(eur) = %q, want €0,0420", got)
	}
	if got := FormatMoney("eur", 2.89, 2); got != "€2,89" {
		t.Fatalf("FormatMoney(eur, 2.89) = %q, want €2,89", got)
	}
	if got := FormatPriceRateUnit("€", 0.10); got != "€0,10" {
		t.Fatalf("FormatPriceRateUnit(€) = %q, want €0,10", got)
	}
	if got := FormatMoney("CHF", 1.25, 2); got != "CHF 1.25" {
		t.Fatalf("FormatMoney(CHF) = %q, want CHF 1.25", got)
	}
	if v, err := ParsePriceValue("2.5€"); err != nil || v != 2.5 {
		t.Fatalf("ParsePriceValue(2.5€) = (%v, %v), want (2.5, nil)", v, err)
	}
	if v, err := ParsePriceValue("€0,10"); err != nil || v != 0.10 {
		t.Fatalf("ParsePriceValue(€0,10) = (%v, %v), want (0.1, nil)", v, err)
	}
}
