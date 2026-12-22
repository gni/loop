package style

import (
	"fmt"
	"image/color"
	"strings"
)

type UITheme struct {
	// Brand & Selection
	Primary   color.Color // Focused titles, active tabs, primary actions
	Secondary color.Color // Auxiliary indicators, breadcrumbs
	Highlight color.Color // Search matches, cursor highlights, badges

	// Surface & Text Hierarchy
	Text       color.Color // Primary readable content
	TextMuted  color.Color // Dimmed content, metadata, hotkey hints
	Background color.Color // Surface background (if controlling canvas)

	// Borders & Dividers
	Border color.Color // Standard/subdued border

	// Functional Status
	Success color.Color // OK, clean state, added lines
	Warning color.Color // Modifying, uncommitted, cautionary thresholds
	Error   color.Color // Failures, deletions, blocking states

	// Syntax Highlighting Profile
	ChromaStyle string
}

func makeTheme(
	primary, secondary, highlight,
	text, textMuted, bg,
	border,
	success, warning, errColor, chroma string,
) UITheme {
	var textColor color.Color
	if text != "" {
		textColor = Color(text)
	}
	return UITheme{
		Primary:     Color(primary),
		Secondary:   Color(secondary),
		Highlight:   Color(highlight),
		Text:        textColor,
		TextMuted:   Color(textMuted),
		Background:  Color(bg),
		Border:      Color(border),
		Success:     Color(success),
		Warning:     Color(warning),
		Error:       Color(errColor),
		ChromaStyle: chroma,
	}
}

func GetTheme(themeName string) UITheme {
	return builtinTheme(themeName)
}

var defaultStudioTheme = makeTheme(
	"#8BB8D6", "#A99BC8", "#D8C38E",
	"#DCE2EA", "#8592A6", "#111317",
	"#333C4A",
	"#7EB89E", "#D6A66C", "#D47A86",
	"github-dark",
)

// Precomputed built-in themes avoid repeated hex parsing and interface boxing
// on every UI frame and hover repaint.
var builtinThemeMap = map[string]UITheme{
	"clear": makeTheme(
		"#7AB0FF", "#9DA7B8", "#B8D4F5",
		"#EAECEF", "#8B94A3", "#121417",
		"#343A42",
		"#6CC08E", "#D9A760", "#E06C75",
		"github-dark",
	),
	"ashen": makeTheme(
		"#C4846C", "#A89C94", "#D4B483",
		"#D5D2CE", "#847F7B", "#121212",
		"#32302F",
		"#8AA382", "#C99D66", "#C66B6B",
		"ashen",
	),
	"graphite": makeTheme(
		"#B4C0D0", "#8E9AA8", "#D2C39A",
		"#D4D7DC", "#7C838E", "#141518",
		"#2E3138",
		"#7CA892", "#C7A36B", "#C7767E",
		"ashen",
	),
	"kanagawa-dragon": makeTheme(
		"#8BA4B0", "#8EA4A2", "#C4B28A",
		"#C5C9C5", "#7A8382", "#181616",
		"#393836",
		"#87A987", "#C49A6C", "#C4746E",
		"kanagawa-dragon",
	),
	"kanagawa": makeTheme(
		"#7E9CD8", "#7AA89F", "#D2B886",
		"#D5D0B6", "#8A897E", "#1F1F28",
		"#3B3B4C",
		"#93B070", "#D4986A", "#CF6F79",
		"kanagawa-wave",
	),
	"everforest": makeTheme(
		"#83B892", "#7FB0AA", "#D2B682",
		"#D0C4A8", "#939F95", "#272E33",
		"#474F54",
		"#9EB87E", "#D49573", "#D68284",
		"evergarden",
	),
	"rose-pine": makeTheme(
		"#95C2CC", "#B59ED4", "#DFB780",
		"#D8D6EC", "#8B87A4", "#232136",
		"#423F56",
		"#84B8A0", "#DFB780", "#D4728C",
		"rose-pine-moon",
	),
	"catppuccin-frappe": makeTheme(
		"#8CAAEE", "#99B3D6", "#DEC48E",
		"#C6D0F5", "#96A0BA", "#303446",
		"#4C5166",
		"#9BC28D", "#DBA682", "#DE8894",
		"catppuccin-frappe",
	),
	"catppuccin-mocha": makeTheme(
		"#89AEEC", "#A6B1E6", "#E3CEA0",
		"#C9D2EE", "#8D93AB", "#1E1E2E",
		"#444658",
		"#9AC996", "#DFA47E", "#DC839C",
		"catppuccin-mocha",
	),
	"tokyo-night": makeTheme(
		"#7B9CE0", "#7DB4CC", "#CEAC74",
		"#BCC5E8", "#7B86AD", "#1A1B26",
		"#39405C",
		"#92BA70", "#CEAC74", "#D8768B",
		"tokyonight-moon",
	),
	"nord": makeTheme(
		"#88B8C8", "#A39EC8", "#D9BE8A",
		"#DCE1E8", "#909EB4", "#2E3440",
		"#4A5466",
		"#9BB488", "#C88A72", "#DE8C94",
		"nordic",
	),
	"minimal": makeTheme(
		"#D8DCE2", "#A4ACB8", "#E6E8EC",
		"#CFD4DC", "#7E8590", "#111317",
		"#343942",
		"#82AE94", "#C9AB78", "#C7787F",
		"ashen",
	),
	"light": makeTheme(
		"#296A92", "#5D5AA6", "#915E18",
		"#1E2430", "#596579", "#FAFAFA",
		"#8E9AAB",
		"#247348", "#915E18", "#C03952",
		"catppuccin-latte",
	),
	"zenburn": makeTheme(
		"#88C2C5", "#8FAFD6", "#DFCFA4",
		"#D4D4C6", "#96968A", "#2B2B2B",
		"#4B4B4B",
		"#7F9F7F", "#D2A78A", "#C28A8A",
		"evergarden",
	),
	"gruvbox": makeTheme(
		"#83A598", "#8CB57B", "#D7A842",
		"#E2D3AD", "#9E907C", "#282828",
		"#4E4743",
		"#A8AE3A", "#D6803A", "#E07265",
		"gruvbox",
	),
	"solarized-dark": makeTheme(
		"#5697C4", "#5FA5A0", "#B8933B",
		"#9AA8A9", "#83969C", "#002B36",
		"#204B56",
		"#859936", "#C46C34", "#E06C69",
		"solarized-dark",
	),
	"amber-crt": makeTheme(
		"#D89E4C", "#B88648", "#E6B86E",
		"#D8B782", "#967C56", "#14100A",
		"#3E3222",
		"#A8A458", "#D89E4C", "#C46A52",
		"gruvbox",
	),
	"green-crt": makeTheme(
		"#7EC48B", "#69A37B", "#B4CFA0",
		"#B5CEB8", "#6C8672", "#0D140F",
		"#283B2E",
		"#7EC48B", "#B8AA66", "#BA736E",
		"evergarden",
	),
	"darcula": makeTheme(
		"#6E9BC8", "#A38CBA", "#C9AE6C",
		"#C2C7CC", "#8D949C", "#2B2B2B",
		"#46494D",
		"#7BA46B", "#C9955A", "#D87B79",
		"darcula",
	),
	"modus": makeTheme(
		"#7CA8D8", "#7DB8B8", "#CFC07A",
		"#DCDCDC", "#8E9298", "#0F1012",
		"#3A3D44",
		"#76B882", "#D0A264", "#D47676",
		"modus-vivendi",
	),
	"paper": makeTheme(
		"#2E6A8C", "#655B96", "#8C5F1E",
		"#23201B", "#5F5A4F", "#F7F4EC",
		"#8C8578",
		"#2D6F47", "#8C5F1E", "#B54149",
		"kanagawa-lotus",
	),
	"solarized-light": makeTheme(
		"#1A6EA8", "#19766E", "#8A6500",
		"#3C4B52", "#586E75", "#FDF6E3",
		"#839496",
		"#5F6E00", "#CB4B16", "#C92D2A",
		"solarized-light",
	),
	"studio": defaultStudioTheme,
}

func builtinTheme(themeName string) UITheme {
	if theme, ok := builtinThemeMap[builtinCanonicalName(themeName)]; ok {
		return theme
	}
	return builtinThemeMap["clear"]
}

// IsSyntaxDisabled reports whether syntax highlighting has been explicitly
// disabled via "off", "none", "false", or "disabled".
func IsSyntaxDisabled(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "off", "none", "false", "disabled":
		return true
	default:
		return false
	}
}

func normalizeChromaStyle(name string) string {
	if IsSyntaxDisabled(name) {
		return "off"
	}
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "everforest":
		return "evergarden"
	case "kanagawa":
		return "kanagawa-wave"
	case "tokyo-night", "tokyonight":
		return "tokyonight-moon"
	case "catppuccin":
		return "catppuccin-mocha"
	case "rosepine":
		return "rose-pine-moon"
	case "modus":
		return "modus-vivendi"
	case "paper":
		return "kanagawa-lotus"
	default:
		return strings.TrimSpace(name)
	}
}

// ResolveConfiguredTheme returns the UITheme configured by theme name and syntax highlighting theme.
func ResolveConfiguredTheme(themeName, syntaxTheme string) UITheme {
	theme := GetTheme(themeName)
	syn := strings.TrimSpace(syntaxTheme)
	if syn != "" && !strings.EqualFold(syn, "auto") {
		theme.ChromaStyle = normalizeChromaStyle(syn)
	}
	return theme
}

// BuiltinThemeNames returns all built-in UI theme identifiers ordered cleanly
// into new-generation and old-school classics.
func BuiltinThemeNames() []string {
	return []string{
		// New generation
		"clear",
		"studio",
		"ashen",
		"graphite",
		"kanagawa-dragon",
		"kanagawa",
		"everforest",
		"rose-pine",
		"catppuccin-frappe",
		"catppuccin-mocha",
		"tokyo-night",
		"nord",
		"minimal",
		"light",
		// Old school
		"zenburn",
		"gruvbox",
		"solarized-dark",
		"amber-crt",
		"green-crt",
		"darcula",
		"modus",
		"paper",
		"solarized-light",
	}
}

// GetThemeNames returns all supported built-in UI theme identifiers.
func GetThemeNames() []string {
	return BuiltinThemeNames()
}

// CanonicalThemeName maps any recognized built-in theme name/alias to its
// canonical identifier. Returns "" for unknown names.
func CanonicalThemeName(name string) string {
	return builtinCanonicalName(name)
}

func builtinCanonicalName(name string) string {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", "default", "dark", "clear", "clean":
		return "clear"
	case "studio":
		return "studio"
	case "ashen", "ember":
		return "ashen"
	case "graphite", "zinc", "slate":
		return "graphite"
	case "kanagawa-dragon", "dragon":
		return "kanagawa-dragon"
	case "kanagawa", "kanagawa-wave":
		return "kanagawa"
	case "everforest":
		return "everforest"
	case "rose-pine", "rose-pine-moon", "rosepine":
		return "rose-pine"
	case "catppuccin-frappe", "frappe":
		return "catppuccin-frappe"
	case "catppuccin", "catppuccin-mocha", "mocha":
		return "catppuccin-mocha"
	case "tokyonight", "tokyo-night", "neon":
		return "tokyo-night"
	case "nord", "nord-calm", "nordic":
		return "nord"
	case "minimal", "mono", "plain":
		return "minimal"
	case "light", "alabaster":
		return "light"
	case "zenburn", "earth-calm", "earth":
		return "zenburn"
	case "gruvbox":
		return "gruvbox"
	case "solarized", "solarized-dark":
		return "solarized-dark"
	case "amber", "amber-crt", "crt-amber":
		return "amber-crt"
	case "green", "green-crt", "crt-green", "phosphor", "vt220":
		return "green-crt"
	case "darcula", "jetbrains":
		return "darcula"
	case "modus", "modus-vivendi", "emacs":
		return "modus"
	case "paper", "parchment", "sepia":
		return "paper"
	case "solarized-light":
		return "solarized-light"
	default:
		return ""
	}
}

// ThemeEra classifies a theme as "new-gen" or "old-school".
func ThemeEra(name string) string {
	switch builtinCanonicalName(name) {
	case "zenburn", "gruvbox", "solarized-dark", "amber-crt", "green-crt", "darcula", "modus", "paper", "solarized-light":
		return "old-school"
	default:
		return "new-gen"
	}
}

// IsLightTheme reports whether a theme targets a light terminal background.
func IsLightTheme(name string) bool {
	return builtinIsLight(name)
}

func builtinIsLight(name string) bool {
	switch builtinCanonicalName(name) {
	case "light", "paper", "solarized-light":
		return true
	default:
		return false
	}
}

// NextThemeName cycles forward (step > 0) or backward (step < 0) through GetThemeNames.
func NextThemeName(current string, step int) string {
	names := GetThemeNames()
	if len(names) == 0 {
		return "clear"
	}
	if step == 0 {
		step = 1
	}
	canon := CanonicalThemeName(current)
	idx := 0
	for i, n := range names {
		if n == canon {
			idx = i
			break
		}
	}
	next := (idx + step) % len(names)
	if next < 0 {
		next += len(names)
	}
	return names[next]
}

// ThemeDescription returns a brief visual description for a built-in theme.
func ThemeDescription(name string) string {
	switch builtinCanonicalName(name) {
	case "studio":
		return "crisp architectural slate"
	case "clear":
		return "clean high-contrast minimal dark"
	case "ashen":
		return "muted ember & charcoal"
	case "graphite":
		return "editorial zinc & silver"
	case "kanagawa-dragon":
		return "sumi ink & muted jade"
	case "kanagawa":
		return "ukiyo-e wave & parchment"
	case "everforest":
		return "soft moss & cedar bark"
	case "rose-pine":
		return "dusky pine & muted plum"
	case "catppuccin-frappe":
		return "subdued slate pastel"
	case "catppuccin-mocha":
		return "velvety dark pastel"
	case "tokyo-night":
		return "muted indigo twilight"
	case "nord":
		return "arctic frost & polar slate"
	case "minimal":
		return "quiet monochrome ink"
	case "light":
		return "crisp alabaster daylight"
	case "zenburn":
		return "classic low-contrast vim charcoal"
	case "gruvbox":
		return "retro warm ochre & umber"
	case "solarized-dark":
		return "classic precision deep teal"
	case "amber-crt":
		return "1980s P3 amber phosphor"
	case "green-crt":
		return "VT220 sage phosphor"
	case "darcula":
		return "classic muted steel IDE"
	case "modus":
		return "Emacs high-legibility dark"
	case "paper":
		return "warm editorial parchment"
	case "solarized-light":
		return "classic warm sand daylight"
	default:
		return "custom palette"
	}
}

// GetSyntaxThemeNames returns standard supported chroma syntax highlighting styles.
func GetSyntaxThemeNames() []string {
	return []string{
		"auto",
		"off",
		"github-dark",
		"ashen",
		"kanagawa-dragon",
		"kanagawa-wave",
		"evergarden",
		"rose-pine-moon",
		"catppuccin-frappe",
		"catppuccin-mocha",
		"tokyonight-moon",
		"tokyonight-night",
		"nordic",
		"nord",
		"gruvbox",
		"solarized-dark",
		"darcula",
		"modus-vivendi",
		"onedark",
		"kanagawa-lotus",
		"modus-operandi",
		"catppuccin-latte",
		"solarized-light",
		"github",
		"monokai",
		"bw",
	}
}

// PromptStyle returns the style for input prompts.
func (t UITheme) PromptStyle() Style {
	return NewStyle().Foreground(t.Primary).Bold(true)
}

// FormatPromptWithQueue formats the prompt prefix with optional queue indicator and theme colors.
func FormatPromptWithQueue(theme UITheme, promptPrefix string, qLen int) (promptStr, fullPrefixPlain string) {
	queuePrefix := ""
	fullPrefixPlain = promptPrefix
	if qLen > 0 {
		queuePrefix = NewStyle().Foreground(theme.Highlight).Bold(true).Render(fmt.Sprintf("[queue: %d] ", qLen))
		fullPrefixPlain = fmt.Sprintf("[queue: %d] %s", qLen, promptPrefix)
	}
	promptStr = queuePrefix + theme.PromptStyle().Render(promptPrefix)
	return promptStr, fullPrefixPlain
}
