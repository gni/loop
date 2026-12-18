package interactive

import (
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"

	"loop/pkg/config"
	"loop/pkg/domain/model"
	"loop/pkg/terminal"
	"loop/pkg/ui/style"
)

const modelPricingMenuTitle = "model pricing (per 1m tokens)"

// RunInteractiveModelPricing opens an interactive TUI for configuring per-model
// USD-per-1M-token rates (input, output, optional cache read/write).
func RunInteractiveModelPricing(
	cfg *config.Config,
	suggestedModels []string,
	theme style.UITheme,
	rlInput io.Reader,
	rlOutput io.Writer,
) (*config.Config, error) {
	cloned, err := config.Clone(cfg)
	if err != nil || cloned == nil {
		return nil, fmt.Errorf("configuration is unavailable")
	}
	if cloned.ModelPricing == nil {
		cloned.ModelPricing = make(map[string]model.Pricing)
	}
	before, err := ConfigSnapshot(cloned)
	if err != nil {
		return nil, err
	}

	isTTY, runErr := WithAltScreenTerminal(rlInput, rlOutput, func() error {
		sr := NewSessionReader(rlInput)
		defer sr.Close()

		sigChan := make(chan os.Signal, 1)
		terminal.NotifyResize(sigChan)
		defer signal.Stop(sigChan)

		itemsProvider := func() []*SettingItem {
			curSym := config.NormalizeCurrency(cloned.Currency)
			currencyPresets := config.CurrencyPresets()
			items := []*SettingItem{
				{
					ID:          "price_show_cost",
					Name:        "show cost in status bar",
					IsBool:      true,
					Value:       func() string { return strconv.FormatBool(cloned.ShowCost) },
					Description: "Display live estimated session cost in the bottom status bar (still visible in /tokens)",
					OnToggle: func() {
						cloned.ShowCost = !cloned.ShowCost
					},
				},
				{
					ID:          "price_currency",
					Name:        "currency",
					Options:     currencyPresets,
					Value:       func() string { return config.NormalizeCurrency(cloned.Currency) },
					EditValue:   func() string { return config.NormalizeCurrency(cloned.Currency) },
					Description: "Currency symbol or code (Space cycles $/€/£/¥; Enter lets you type any custom code like CHF)",
					OnToggle: func() {
						idx := slices.Index(currencyPresets, config.NormalizeCurrency(cloned.Currency))
						cloned.Currency = currencyPresets[(idx+1)%len(currencyPresets)]
					},
					OnEdit: func(newVal string) error {
						cloned.Currency = config.NormalizeCurrency(newVal)
						return nil
					},
				},
				{
					ID:          "price_add",
					Name:        "+ Add / set model price",
					Value:       func() string { return fmt.Sprintf("%d priced", len(cloned.ModelPricing)) },
					Description: fmt.Sprintf("Set price per 1M tokens (%s: input, output, optional cache read/write) for a model", curSym),
					OnAction: MenuAction(func() error {
						return addModelPriceWizard(cloned, suggestedModels, sr, sigChan, rlOutput, theme)
					}),
				},
			}

			for _, key := range slices.Sorted(maps.Keys(cloned.ModelPricing)) {
				modelID := key
				items = append(items,
					&SettingItem{
						ID:   "price_hdr_" + modelID,
						Name: "model: " + modelID,
						Value: func() string {
							return config.FormatPricingSummaryIn(cloned.Currency, cloned.ModelPricing[modelID])
						},
						Description: fmt.Sprintf("Pricing for '%s' (%s per 1M tokens). Edit fields below or delete.", modelID, curSym),
					},
					&SettingItem{
						ID:   "price_in_" + modelID,
						Name: "  input (" + curSym + "/1M)",
						Value: func() string {
							return formatPriceField(cloned.Currency, cloned.ModelPricing[modelID].Input)
						},
						EditValue:   func() string { return strconv.FormatFloat(cloned.ModelPricing[modelID].Input, 'f', -1, 64) },
						Description: fmt.Sprintf("Input prompt price in %s per 1M tokens", curSym),
						OnEdit: func(newVal string) error {
							v, err := config.ParsePriceValue(newVal)
							if err != nil {
								return err
							}
							p := cloned.ModelPricing[modelID]
							p.Input = v
							cloned.ModelPricing[modelID] = p
							return nil
						},
					},
					&SettingItem{
						ID:   "price_out_" + modelID,
						Name: "  output (" + curSym + "/1M)",
						Value: func() string {
							return formatPriceField(cloned.Currency, cloned.ModelPricing[modelID].Output)
						},
						EditValue:   func() string { return strconv.FormatFloat(cloned.ModelPricing[modelID].Output, 'f', -1, 64) },
						Description: fmt.Sprintf("Output completion price in %s per 1M tokens", curSym),
						OnEdit: func(newVal string) error {
							v, err := config.ParsePriceValue(newVal)
							if err != nil {
								return err
							}
							p := cloned.ModelPricing[modelID]
							p.Output = v
							cloned.ModelPricing[modelID] = p
							return nil
						},
					},
					&SettingItem{
						ID:   "price_cr_" + modelID,
						Name: "  cache read (" + curSym + "/1M)",
						Value: func() string {
							if cr := cloned.ModelPricing[modelID].CacheRead; cr != nil {
								return formatPriceField(cloned.Currency, *cr)
							}
							return "(same as input)"
						},
						EditValue: func() string {
							if cr := cloned.ModelPricing[modelID].CacheRead; cr != nil {
								return strconv.FormatFloat(*cr, 'f', -1, 64)
							}
							return ""
						},
						Description: fmt.Sprintf("Optional cached-input read price in %s per 1M tokens (leave empty to use input price)", curSym),
						OnEdit: func(newVal string) error {
							p := cloned.ModelPricing[modelID]
							if strings.TrimSpace(newVal) == "" {
								p.CacheRead = nil
							} else {
								v, err := config.ParsePriceValue(newVal)
								if err != nil {
									return err
								}
								p.CacheRead = &v
							}
							cloned.ModelPricing[modelID] = p
							return nil
						},
					},
					&SettingItem{
						ID:   "price_cw_" + modelID,
						Name: "  cache write (" + curSym + "/1M)",
						Value: func() string {
							if cw := cloned.ModelPricing[modelID].CacheWrite; cw != nil {
								return formatPriceField(cloned.Currency, *cw)
							}
							return "(same as input)"
						},
						EditValue: func() string {
							if cw := cloned.ModelPricing[modelID].CacheWrite; cw != nil {
								return strconv.FormatFloat(*cw, 'f', -1, 64)
							}
							return ""
						},
						Description: fmt.Sprintf("Optional cache-creation write price in %s per 1M tokens (leave empty to use input price)", curSym),
						OnEdit: func(newVal string) error {
							p := cloned.ModelPricing[modelID]
							if strings.TrimSpace(newVal) == "" {
								p.CacheWrite = nil
							} else {
								v, err := config.ParsePriceValue(newVal)
								if err != nil {
									return err
								}
								p.CacheWrite = &v
							}
							cloned.ModelPricing[modelID] = p
							return nil
						},
					},
					&SettingItem{
						ID:          "price_del_" + modelID,
						Name:        "  delete price",
						Value:       func() string { return "[delete]" },
						Description: fmt.Sprintf("Remove saved price for '%s'", modelID),
						OnToggle: func() {
							delete(cloned.ModelPricing, modelID)
						},
					},
				)
			}
			return items
		}

		extraRender := func(buf *strings.Builder) {
			if len(cloned.ModelPricing) == 0 {
				return
			}
			sym := config.NormalizeCurrency(cloned.Currency)
			buf.WriteString("\n  " + style.NewStyle().Foreground(theme.Primary).Bold(true).Render("configured model prices:") + "\n")
			for _, id := range slices.Sorted(maps.Keys(cloned.ModelPricing)) {
				idStyled := style.NewStyle().Foreground(theme.Secondary).Bold(true).Render(fmt.Sprintf("%-26s", style.TruncateRunes(id, 26)))
				buf.WriteString(fmt.Sprintf("  %s %s  %s\n", sym, idStyled, config.FormatPricingSummaryIn(cloned.Currency, cloned.ModelPricing[id])))
			}
		}

		return RunSettingsMenuLoop(sr, rlOutput, theme, modelPricingMenuTitle, itemsProvider, extraRender)
	})
	if !isTTY {
		return nil, fmt.Errorf("interactive model pricing menu requires a TTY")
	}
	changed, err := FinalizeConfigModal(before, cloned, runErr)
	if err != nil || !changed {
		return nil, err
	}
	if err := cloned.ValidateSettings(); err != nil {
		return nil, err
	}
	return cloned, nil
}

func formatPriceField(currency string, v float64) string {
	return config.FormatPriceRateUnit(currency, v)
}

func addModelPriceWizard(
	cloned *config.Config,
	suggestedModels []string,
	sr *SessionReader,
	signals chan os.Signal,
	w io.Writer,
	theme style.UITheme,
) error {
	var options []string
	var ids []string
	seen := make(map[string]bool)
	addCandidate := func(id, tag string) {
		id = strings.TrimSpace(id)
		if id == "" || seen[strings.ToLower(id)] {
			return
		}
		seen[strings.ToLower(id)] = true
		ids = append(ids, id)
		label := id
		if p, ok := cloned.ModelPricing[id]; ok {
			label = fmt.Sprintf("%-30s (%s)", style.TruncateRunes(id, 30), config.FormatPricingSummaryIn(cloned.Currency, p))
		} else if tag != "" {
			label = fmt.Sprintf("%-30s (%s)", style.TruncateRunes(id, 30), tag)
		}
		options = append(options, label)
	}
	if cloned.Model != "" {
		if cloned.ActiveProvider != "" {
			addCandidate(config.ModelPricingKey(cloned.ActiveProvider, cloned.Model), "active provider & model")
		}
		addCandidate(cloned.Model, "active model, all providers")
	}
	for _, m := range suggestedModels {
		addCandidate(m, "")
	}
	if cloned.ActiveProvider != "" {
		addCandidate(cloned.ActiveProvider+":default", "all models on "+cloned.ActiveProvider)
	}
	for _, pName := range slices.Sorted(maps.Keys(cloned.Providers)) {
		if pName != "" && pName != cloned.ActiveProvider {
			addCandidate(pName+":default", "all models on "+pName)
		}
	}
	addCandidate("default", "global fallback for any unpriced model")
	ids = append(ids, "__custom__")
	options = append(options, "custom key...                  (provider:model or model)")

	idx, err := RunInteractiveSelect(sr, signals, w, "Set model price / 1 of 4 · Select provider:model", options, theme)
	if err != nil {
		return err
	}
	modelID := ids[idx]
	if modelID == "__custom__" {
		raw, err := ReadMenuField(sr, signals, w, theme, "Set model price / 1 of 4 · Key", "Format: <provider>:<model> (e.g. openrouter:gpt-4o, local:default) or global <model>.", "Provider:Model", "", func(v string) error {
			if strings.TrimSpace(v) == "" {
				return fmt.Errorf("pricing key cannot be empty")
			}
			return nil
		})
		if err != nil {
			return err
		}
		modelID = strings.TrimSpace(raw)
	}

	return editModelPricingFields(cloned, modelID, sr, signals, w, theme)
}

func editModelPricingFields(
	cloned *config.Config,
	modelID string,
	sr *SessionReader,
	signals chan os.Signal,
	w io.Writer,
	theme style.UITheme,
) error {
	existing := cloned.ModelPricing[modelID]
	inDefault := ""
	outDefault := ""
	crDefault := ""
	cwDefault := ""
	if _, ok := cloned.ModelPricing[modelID]; ok {
		inDefault = strconv.FormatFloat(existing.Input, 'f', -1, 64)
		outDefault = strconv.FormatFloat(existing.Output, 'f', -1, 64)
		if existing.CacheRead != nil {
			crDefault = strconv.FormatFloat(*existing.CacheRead, 'f', -1, 64)
		}
		if existing.CacheWrite != nil {
			cwDefault = strconv.FormatFloat(*existing.CacheWrite, 'f', -1, 64)
		}
	}

	sym := config.NormalizeCurrency(cloned.Currency)
	inRaw, err := ReadMenuField(sr, signals, w, theme, "Set price ("+modelID+") / Input", fmt.Sprintf("Input price in %s per 1M tokens (e.g. 2.50, 0 for free/local; leave empty to clear price).", sym), fmt.Sprintf("Input (%s/1M)", sym), inDefault, func(v string) error {
		if strings.TrimSpace(v) == "" {
			return nil
		}
		_, err := config.ParsePriceValue(v)
		return err
	})
	if err != nil {
		return err
	}
	if strings.TrimSpace(inRaw) == "" {
		cloned.RemoveModelPricing(modelID)
		return nil
	}
	inPrice, _ := config.ParsePriceValue(inRaw)

	outRaw, err := ReadMenuField(sr, signals, w, theme, "Set price ("+modelID+") / Output", fmt.Sprintf("Output price in %s per 1M tokens (e.g. 10.00, 0 for free/local).", sym), fmt.Sprintf("Output (%s/1M)", sym), outDefault, func(v string) error {
		_, err := config.ParsePriceValue(v)
		return err
	})
	if err != nil {
		return err
	}
	outPrice, _ := config.ParsePriceValue(outRaw)

	crRaw, err := ReadMenuField(sr, signals, w, theme, "Set price ("+modelID+") / Cache read", fmt.Sprintf("Optional cached input price in %s per 1M tokens (Enter = same as input).", sym), fmt.Sprintf("Cache read (%s/1M)", sym), crDefault, func(v string) error {
		if strings.TrimSpace(v) == "" {
			return nil
		}
		_, err := config.ParsePriceValue(v)
		return err
	})
	if err != nil {
		return err
	}
	cwRaw, err := ReadMenuField(sr, signals, w, theme, "Set price ("+modelID+") / Cache write", fmt.Sprintf("Optional cache write price in %s per 1M tokens (Enter = same as input).", sym), fmt.Sprintf("Cache write (%s/1M)", sym), cwDefault, func(v string) error {
		if strings.TrimSpace(v) == "" {
			return nil
		}
		_, err := config.ParsePriceValue(v)
		return err
	})
	if err != nil {
		return err
	}

	pricing := model.Pricing{Input: inPrice, Output: outPrice}
	if strings.TrimSpace(crRaw) != "" {
		v, _ := config.ParsePriceValue(crRaw)
		pricing.CacheRead = &v
	}
	if strings.TrimSpace(cwRaw) != "" {
		v, _ := config.ParsePriceValue(cwRaw)
		pricing.CacheWrite = &v
	}
	return cloned.SetModelPricing(modelID, pricing)
}
