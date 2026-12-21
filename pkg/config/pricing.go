package config

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/gni/loop/pkg/domain/model"
)

// CurrencyPresets returns the built-in cycleable currency symbols.
func CurrencyPresets() []string {
	return []string{"$", "€", "£", "¥"}
}

// NormalizeCurrency maps common currency names/codes to symbols and preserves
// any custom short currency symbol or code (default "$").
func NormalizeCurrency(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "$"
	}
	switch strings.ToLower(trimmed) {
	case "$", "usd", "us$", "dollar", "dollars":
		return "$"
	case "€", "eur", "euro", "euros":
		return "€"
	case "£", "gbp", "pound", "pounds":
		return "£"
	case "¥", "jpy", "cny", "yen", "yuan":
		return "¥"
	}
	runes := []rune(trimmed)
	if len(runes) > 6 {
		trimmed = string(runes[:6])
	}
	return trimmed
}

func formatCurrencyNumber(sym, num string) string {
	if sym == "€" {
		num = strings.Replace(num, ".", ",", 1)
	}
	if utf8.RuneCountInString(sym) == 1 {
		return sym + num
	}
	return sym + " " + num
}

// FormatMoney formats an amount with the user's configured currency symbol or code.
func FormatMoney(currency string, amount float64, decimals int) string {
	sym := NormalizeCurrency(currency)
	return formatCurrencyNumber(sym, strconv.FormatFloat(amount, 'f', decimals, 64))
}

// FormatPriceRateUnit formats a rate with currency symbol (e.g. "$2.50", "€2,50", "CHF 2.50").
func FormatPriceRateUnit(currency string, v float64) string {
	sym := NormalizeCurrency(currency)
	return formatCurrencyNumber(sym, formatPriceRate(v))
}

func ClonePricing(p *model.Pricing) *model.Pricing {
	if p == nil {
		return nil
	}
	cp := *p
	if p.CacheRead != nil {
		v := *p.CacheRead
		cp.CacheRead = &v
	}
	if p.CacheWrite != nil {
		v := *p.CacheWrite
		cp.CacheWrite = &v
	}
	return &cp
}

func CopyModelPricing(src map[string]model.Pricing) map[string]model.Pricing {
	if src == nil {
		return nil
	}
	out := make(map[string]model.Pricing, len(src))
	for k, v := range src {
		out[k] = *ClonePricing(&v)
	}
	return out
}

func ValidatePricing(label string, p model.Pricing) error {
	check := func(field string, v float64) error {
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			return fmt.Errorf("%s.%s must be a non-negative finite number", label, field)
		}
		return nil
	}
	if err := check("input", p.Input); err != nil {
		return err
	}
	if err := check("output", p.Output); err != nil {
		return err
	}
	if p.CacheRead != nil {
		if err := check("cache_read", *p.CacheRead); err != nil {
			return err
		}
	}
	if p.CacheWrite != nil {
		if err := check("cache_write", *p.CacheWrite); err != nil {
			return err
		}
	}
	return nil
}

// ParsePriceValue parses a per-1M-tokens price string such as "2.5", "2,50", "$10.00", "€0,10", or "2,5€".
func ParsePriceValue(raw string) (float64, error) {
	cleaned := strings.TrimSpace(raw)
	cleaned = strings.Trim(cleaned, "$€£¥ \t")
	if cleaned == "" {
		return 0, fmt.Errorf("price cannot be empty")
	}
	if strings.Count(cleaned, ",") == 1 && !strings.Contains(cleaned, ".") {
		cleaned = strings.Replace(cleaned, ",", ".", 1)
	}
	v, err := strconv.ParseFloat(cleaned, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0, fmt.Errorf("price %q must be a non-negative number (per 1M tokens)", raw)
	}
	return v, nil
}

// ModelPricingKey formats a provider-scoped pricing key ("provider:model") when
// provider is non-empty, or a global model key otherwise.
func ModelPricingKey(providerName, modelID string) string {
	providerName = strings.TrimSpace(providerName)
	modelID = strings.TrimSpace(modelID)
	if providerName == "" {
		return modelID
	}
	if modelID == "" {
		return providerName + ":default"
	}
	return providerName + ":" + modelID
}

func FormatPricingSummary(p model.Pricing) string {
	return FormatPricingSummaryIn("$", p)
}

func FormatPricingSummaryIn(currency string, p model.Pricing) string {
	var b strings.Builder
	fmt.Fprintf(&b, "in:%s out:%s", FormatPriceRateUnit(currency, p.Input), FormatPriceRateUnit(currency, p.Output))
	if p.CacheRead != nil {
		fmt.Fprintf(&b, " cache_r:%s", FormatPriceRateUnit(currency, *p.CacheRead))
	}
	if p.CacheWrite != nil {
		fmt.Fprintf(&b, " cache_w:%s", FormatPriceRateUnit(currency, *p.CacheWrite))
	}
	b.WriteString(" /1M")
	return b.String()
}

func formatPriceRate(v float64) string {
	s := strconv.FormatFloat(v, 'f', 4, 64)
	s = strings.TrimRight(s, "0")
	if strings.HasSuffix(s, ".") {
		s += "00"
	} else if idx := strings.IndexByte(s, '.'); idx >= 0 && len(s)-idx == 2 {
		s += "0"
	}
	return s
}

func modelBaseName(id string) string {
	id = strings.TrimSpace(id)
	if idx := strings.LastIndexByte(id, '/'); idx >= 0 && idx+1 < len(id) {
		return id[idx+1:]
	}
	return id
}

// isProviderScopedKey reports whether key starts with a configured provider
// prefix ("<provider>:") while avoiding false positives on Ollama-style tags
// like "qwen2.5-coder:32b".
func (c *Config) isProviderScopedKey(key string) (provider string, rest string, ok bool) {
	idx := strings.IndexByte(key, ':')
	if idx <= 0 || idx+1 >= len(key) {
		return "", "", false
	}
	prefix := key[:idx]
	rest = key[idx+1:]
	if strings.EqualFold(rest, "default") {
		return prefix, rest, true
	}
	for pName := range c.Providers {
		if strings.EqualFold(pName, prefix) {
			return pName, rest, true
		}
	}
	return "", "", false
}

func (c *Config) lookupExactOrFoldPricing(target string) *model.Pricing {
	if p, ok := c.ModelPricing[target]; ok {
		return ClonePricing(&p)
	}
	for key, p := range c.ModelPricing {
		if strings.EqualFold(key, target) {
			return ClonePricing(&p)
		}
	}
	return nil
}

// PricingForModel resolves USD-per-1M pricing in strict provider-first order:
//  1. ModelPricing["<provider>:<model>"] (exact, case-insensitive, or base name)
//  2. Providers["<provider>"].Models[].Pricing
//  3. ModelPricing["<provider>:default"]
//  4. Global ModelPricing["<model>"] (exact, case-insensitive, or base name;
//     never borrows a key scoped to a different provider)
//  5. Global ModelPricing["default"]
func (c *Config) PricingForModel(providerName, modelID string) *model.Pricing {
	if c == nil {
		return nil
	}
	prov := strings.TrimSpace(providerName)
	id := strings.TrimSpace(modelID)
	base := modelBaseName(id)

	// 1. Provider-scoped ModelPricing entry ("provider:model").
	if prov != "" && id != "" && len(c.ModelPricing) > 0 {
		if p := c.lookupExactOrFoldPricing(prov + ":" + id); p != nil {
			return p
		}
		if base != "" && base != id {
			if p := c.lookupExactOrFoldPricing(prov + ":" + base); p != nil {
				return p
			}
		}
		prefix := strings.ToLower(prov) + ":"
		for key, p := range c.ModelPricing {
			if strings.HasPrefix(strings.ToLower(key), prefix) {
				scopedModel := key[len(prefix):]
				if !strings.EqualFold(scopedModel, "default") && strings.EqualFold(modelBaseName(scopedModel), base) {
					return ClonePricing(&p)
				}
			}
		}
	}

	// 2. Provider's own configured models list in providers.json.
	if prov != "" && id != "" && len(c.Providers) > 0 {
		if prof, ok := c.Providers[prov]; ok {
			for _, m := range prof.Models {
				if m.Pricing != nil && strings.EqualFold(m.ID, id) {
					return ClonePricing(m.Pricing)
				}
			}
		}
	}

	// 3. Provider-scoped default ("provider:default").
	if prov != "" && len(c.ModelPricing) > 0 {
		if p := c.lookupExactOrFoldPricing(prov + ":default"); p != nil {
			return p
		}
	}

	// 4. Global (unscoped) ModelPricing entry ("model").
	if id != "" && len(c.ModelPricing) > 0 {
		if p := c.lookupExactOrFoldPricing(id); p != nil {
			return p
		}
		for key, p := range c.ModelPricing {
			if strings.EqualFold(key, "default") {
				continue
			}
			if _, _, scoped := c.isProviderScopedKey(key); scoped {
				continue
			}
			if strings.EqualFold(modelBaseName(key), base) {
				return ClonePricing(&p)
			}
		}
	}

	// Fallback to any provider's model entry only when caller passed no provider.
	if prov == "" && id != "" && len(c.Providers) > 0 {
		for _, prof := range c.Providers {
			for _, m := range prof.Models {
				if m.Pricing != nil && strings.EqualFold(m.ID, id) {
					return ClonePricing(m.Pricing)
				}
			}
		}
	}

	// 5. Global default fallback.
	if len(c.ModelPricing) > 0 {
		if p := c.lookupExactOrFoldPricing("default"); p != nil {
			return p
		}
	}
	return nil
}

func (c *Config) SetModelPricing(modelID string, p model.Pricing) error {
	if c == nil {
		return fmt.Errorf("config is nil")
	}
	id := strings.TrimSpace(modelID)
	if id == "" {
		return fmt.Errorf("model ID cannot be empty")
	}
	if err := ValidatePricing("model_pricing."+id, p); err != nil {
		return err
	}
	if c.ModelPricing == nil {
		c.ModelPricing = make(map[string]model.Pricing)
	}
	c.ModelPricing[id] = *ClonePricing(&p)
	return nil
}

func (c *Config) RemoveModelPricing(modelID string) bool {
	if c == nil || len(c.ModelPricing) == 0 {
		return false
	}
	id := strings.TrimSpace(modelID)
	if _, ok := c.ModelPricing[id]; ok {
		delete(c.ModelPricing, id)
		return true
	}
	for key := range c.ModelPricing {
		if strings.EqualFold(key, id) {
			delete(c.ModelPricing, key)
			return true
		}
	}
	return false
}
