package interactive

import (
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"

	"loop/pkg/config"
	"loop/pkg/terminal"
	"loop/pkg/ui/style"
)

func CloneProviderConfig(cfg *config.Config) *config.Config {
	if cfg == nil {
		return nil
	}
	cloned, err := config.Clone(cfg)
	if err != nil || cloned == nil {
		fallback := *cfg
		fallback.Providers = make(map[string]config.ProviderConfig, len(cfg.Providers))
		maps.Copy(fallback.Providers, cfg.Providers)
		fallback.ModelPricing = config.CopyModelPricing(cfg.ModelPricing)
		return &fallback
	}
	if cloned.Providers == nil {
		cloned.Providers = make(map[string]config.ProviderConfig)
	}
	return cloned
}

func RunInteractiveProviderConfig(
	cfg *config.Config,
	theme style.UITheme,
	rlInput io.Reader,
	rlOutput io.Writer,
	configPath string,
) (*config.Config, error) {
	clonedConfig := CloneProviderConfig(cfg)
	if clonedConfig == nil {
		return nil, fmt.Errorf("provider configuration is unavailable")
	}
	cloned := *clonedConfig
	if cloned.Providers == nil {
		cloned.Providers = make(map[string]config.ProviderConfig)
	}
	before, err := ConfigSnapshot(&cloned)
	if err != nil {
		return nil, err
	}

	isTTY, err := WithAltScreenTerminal(rlInput, rlOutput, func() error {
		sr := NewSessionReader(rlInput)
		defer sr.Close()

		itemsProvider := func() []*SettingItem {
			var items []*SettingItem
			var pNames []string
			for p := range cloned.Providers {
				pNames = append(pNames, p)
			}
			sort.Strings(pNames)

			for _, pn := range pNames {
				pName := pn
				items = append(items,
					&SettingItem{
						ID:   "prov_act_" + pName,
						Name: "provider: " + pName,
						Value: func() string {
							if cloned.ActiveProvider == pName {
								return "➔ ACTIVE"
							}
							return "select"
						},
						Description: fmt.Sprintf("Press Enter to set '%s' as the active provider", pName),
						OnToggle: func() {
							cloned.ActiveProvider = pName
						},
					},
					&SettingItem{
						ID:   "prov_model_" + pName,
						Name: "  model",
						Value: func() string {
							if curr := cloned.Providers[pName]; curr.Model != "" {
								return curr.Model
							}
							return "(not set)"
						},
						EditValue:   func() string { return cloned.Providers[pName].Model },
						Description: fmt.Sprintf("Model identifier to request for '%s'", pName),
						OnEdit: func(newVal string) error {
							curr := cloned.Providers[pName]
							curr.Model = strings.TrimSpace(newVal)
							cloned.Providers[pName] = curr
							if pName == cloned.ActiveProvider {
								cloned.Model = curr.Model
							}
							return nil
						},
					},
					&SettingItem{
						ID:   "prov_price_" + pName,
						Name: "  price (" + config.NormalizeCurrency(cloned.Currency) + "/1M)",
						Value: func() string {
							curr := cloned.Providers[pName]
							if p := cloned.PricingForModel(pName, curr.Model); p != nil {
								return config.FormatPricingSummaryIn(cloned.Currency, *p)
							}
							return "(not set)"
						},
						Description: fmt.Sprintf("Set per-1M-token pricing for '%s' (scoped to %s:<model>)", pName, pName),
						OnAction: MenuAction(func() error {
							signals := make(chan os.Signal, 1)
							terminal.NotifyResize(signals)
							defer signal.Stop(signals)
							key := config.ModelPricingKey(pName, cloned.Providers[pName].Model)
							return editModelPricingFields(&cloned, key, sr, signals, rlOutput, theme)
						}),
					},
					&SettingItem{
						ID:          "prov_endpoint_" + pName,
						Name:        "  endpoint",
						Value:       func() string { return cloned.Providers[pName].Endpoint },
						Description: fmt.Sprintf("Base API endpoint URL for '%s'", pName),
						OnEdit: func(newVal string) error {
							newVal = strings.TrimSpace(newVal)
							if newVal == "" {
								return fmt.Errorf("endpoint URL cannot be empty")
							}
							curr := cloned.Providers[pName]
							curr.Endpoint = newVal
							cloned.Providers[pName] = curr
							return nil
						},
					},
					&SettingItem{
						ID:   "prov_key_" + pName,
						Name: "  api key",
						Value: func() string {
							return MaskAPIKey(cloned.Providers[pName].APIKey)
						},
						EditValue:   func() string { return cloned.Providers[pName].APIKey },
						Secret:      true,
						SecretMask:  MaskAPIKeyInput,
						Description: fmt.Sprintf("API key or env reference ($VAR) for '%s'", pName),
						OnEdit: func(newVal string) error {
							curr := cloned.Providers[pName]
							curr.APIKey = strings.TrimSpace(newVal)
							cloned.Providers[pName] = curr
							return nil
						},
					},
					&SettingItem{
						ID:   "prov_timeout_" + pName,
						Name: "  timeout (s)",
						Value: func() string {
							if cloned.Providers[pName].Timeout > 0 {
								return fmt.Sprintf("%ds", cloned.Providers[pName].Timeout)
							}
							return "default"
						},
						EditValue: func() string {
							if t := cloned.Providers[pName].Timeout; t > 0 {
								return strconv.Itoa(t)
							}
							return ""
						},
						Description: fmt.Sprintf("Timeout in seconds for '%s' (0 to use default)", pName),
						OnEdit: func(newVal string) error {
							newVal = strings.TrimSpace(newVal)
							if newVal == "" {
								curr := cloned.Providers[pName]
								curr.Timeout = 0
								cloned.Providers[pName] = curr
								if pName == cloned.ActiveProvider {
									cloned.Timeout = 0
								}
								return nil
							}
							sec, err := strconv.Atoi(newVal)
							if err != nil || sec < 0 {
								return fmt.Errorf("must be a non-negative integer")
							}
							curr := cloned.Providers[pName]
							curr.Timeout = sec
							cloned.Providers[pName] = curr
							if pName == cloned.ActiveProvider {
								cloned.Timeout = sec
							}
							return nil
						},
					},
					&SettingItem{
						ID:          "prov_del_" + pName,
						Name:        "  [ delete " + pName + " ]",
						Value:       func() string { return "" },
						Description: fmt.Sprintf("Remove the provider '%s'", pName),
						OnToggle: func() {
							delete(cloned.Providers, pName)
							if cloned.ActiveProvider == pName {
								cloned.ActiveProvider = ""
								if _, ok := cloned.Providers["default"]; ok {
									cloned.ActiveProvider = "default"
								}
							}
						},
					},
				)
			}

			items = append(items, &SettingItem{
				ID:          "action_add",
				Name:        "[ add new provider ]",
				Value:       func() string { return "" },
				Description: "Configure a new endpoint provider profile",
				OnAction: MenuAction(func() error {
					signals := make(chan os.Signal, 1)
					terminal.NotifyResize(signals)
					defer signal.Stop(signals)

					pName, err := ReadMenuField(sr, signals, rlOutput, theme, "Add provider", "Name for this provider profile (e.g. brain, ollama, groq).", "Provider name", "", func(val string) error {
						val = strings.TrimSpace(val)
						if val == "" {
							return fmt.Errorf("provider name cannot be empty")
						}
						if _, exists := cloned.Providers[val]; exists {
							return fmt.Errorf("provider '%s' already exists", val)
						}
						return nil
					})
					if err != nil {
						return err
					}
					pName = strings.TrimSpace(pName)

					pURL, err := ReadMenuField(sr, signals, rlOutput, theme, "Add provider / "+MenuDisplayText(pName), "Base API endpoint URL for this provider.", "Endpoint URL", "", func(val string) error {
						if strings.TrimSpace(val) == "" {
							return fmt.Errorf("endpoint URL cannot be empty")
						}
						return nil
					})
					if err != nil {
						return err
					}
					pURL = strings.TrimSpace(pURL)

					pModel, err := ReadMenuField(sr, signals, rlOutput, theme, "Add provider / "+MenuDisplayText(pName), "Model identifier to request (optional).", "Model", "", nil)
					if err != nil {
						return err
					}
					pModel = strings.TrimSpace(pModel)

					pKey, err := ReadMenuMaskedField(sr, signals, rlOutput, theme, "Add provider / "+MenuDisplayText(pName), "API key or env reference ($VAR) (optional).", "API key", "", MaskAPIKeyInput, nil)
					if err != nil {
						return err
					}
					pKey = strings.TrimSpace(pKey)

					if cloned.Providers == nil {
						cloned.Providers = make(map[string]config.ProviderConfig)
					}
					cloned.Providers[pName] = config.ProviderConfig{
						Name:     pName,
						Endpoint: pURL,
						Model:    pModel,
						APIKey:   pKey,
						Timeout:  cloned.Timeout,
					}
					cloned.ActiveProvider = pName
					return nil
				}),
			})

			return items
		}

		extraRender := func(buf *strings.Builder) {
			if len(cloned.Providers) == 0 {
				return
			}
			buf.WriteString("\n  " + style.NewStyle().Foreground(theme.Primary).Bold(true).Render("provider overview:") + "\n")

			var keys []string
			for k := range cloned.Providers {
				keys = append(keys, k)
			}
			sort.Strings(keys)

			for _, name := range keys {
				p := cloned.Providers[name]
				marker := "   "
				nameColor := theme.Secondary
				if name == cloned.ActiveProvider {
					marker = " ➔ "
					nameColor = theme.Success
				}
				nameStyled := style.NewStyle().Foreground(nameColor).Bold(true).Render(fmt.Sprintf("%-12s", name))

				modelStr := p.Model
				if modelStr == "" {
					modelStr = "default"
				}
				if len(modelStr) > 20 {
					modelStr = modelStr[:17] + "..."
				}

				timeoutStr := ""
				if p.Timeout > 0 {
					timeoutStr = fmt.Sprintf(" (%ds)", p.Timeout)
				}

				buf.WriteString(fmt.Sprintf("  %s%s model: %-20s  url: %s%s\n", marker, nameStyled, modelStr, p.Endpoint, timeoutStr))
			}
		}

		return RunSettingsMenuLoop(sr, rlOutput, theme, "endpoint providers config", itemsProvider, extraRender)
	})
	if !isTTY {
		return nil, fmt.Errorf("interactive provider menu requires a TTY")
	}
	changed, err := FinalizeConfigModal(before, &cloned, err)
	if err != nil || !changed {
		return nil, err
	}
	if cloned.ActiveProvider != "" {
		if err := cloned.ActivateProvider(cloned.ActiveProvider); err != nil {
			return nil, err
		}
	}
	return &cloned, nil
}
