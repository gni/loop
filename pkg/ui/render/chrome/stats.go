package chrome

import (
	"fmt"
	"image/color"
	"strings"

	"github.com/gni/loop/pkg/ui/style"
)

func formatPromptSeparatorLine(showThinking bool, reasoningEffort string, showAutoBadge, autoApprove bool, theme style.UITheme, width int, gitBranch ...string) string {
	line, _ := formatPromptSeparatorLayout(showThinking, reasoningEffort, showAutoBadge, autoApprove, false, false, "", HoverNone, false, 0, theme, width, gitBranch...)
	return line
}

func formatPromptSeparatorLayout(showThinking bool, reasoningEffort string, showAutoBadge, autoApprove, showCommandsBtn, commandsOpen bool, activeThemeName string, hovered HoverTarget, expandTooltips bool, sepRow int, theme style.UITheme, width int, gitBranch ...string) (string, []Hitbox) {
	available := width - 1
	if available <= 0 {
		return "", nil
	}

	borderStyle := style.NewStyle().Foreground(theme.Border)
	branchStyle := style.NewStyle().Foreground(theme.TextMuted)
	autoOnStyle := style.NewStyle().Foreground(theme.Secondary)
	autoOffStyle := style.NewStyle().Foreground(theme.Border)

	// Optional right-hand badges: slash commands button ("/"), theme switcher ("◐"),
	// auto-approve icon ("↯", soft theme secondary accent when auto_approve is on,
	// dim border color when off so it remains clickable/tappable on desktop and mobile),
	// and reasoning badge ("∴ low", "∴ med", "∴ high", "∴ max", "∴ off") unless hidden.
	// Clickable buttons always highlight on hover; when expandTooltips is true they
	// also expand inline into descriptive labels.
	effort := strings.ToLower(strings.TrimSpace(reasoningEffort))
	showBadge := effort != "hidden"

	type rightPart struct {
		target   HoverTarget
		raw      string
		styled   string
		padLeft  int
		padRight int
	}
	type badgeSpec struct {
		target      HoverTarget
		raw         string
		hoverRaw    string
		baseStyle   style.Style
		hoverAccent color.Color
		styled      string
		padLeft     int
		padRight    int
	}
	buildBadge := func(b badgeSpec) rightPart {
		if hovered == b.target {
			raw := b.raw
			padL, padR := b.padLeft, b.padRight
			if expandTooltips && b.hoverRaw != "" {
				raw = b.hoverRaw
				padL, padR = 0, 1
			}
			return rightPart{
				target:   b.target,
				raw:      raw,
				styled:   style.HoverButtonStyle(theme, b.hoverAccent).Render(raw),
				padLeft:  padL,
				padRight: padR,
			}
		}
		styled := b.styled
		if styled == "" {
			styled = b.baseStyle.Render(b.raw)
		}
		return rightPart{
			target:   b.target,
			raw:      b.raw,
			styled:   styled,
			padLeft:  b.padLeft,
			padRight: b.padRight,
		}
	}

	var specs []badgeSpec
	if showCommandsBtn {
		cmdStyle := style.NewStyle().Foreground(theme.TextMuted)
		if commandsOpen {
			cmdStyle = style.NewStyle().Foreground(theme.Primary).Bold(true)
		}
		themeLabel := style.TruncateCells(strings.TrimSpace(activeThemeName), 20)
		if themeLabel == "" {
			themeLabel = "studio"
		}
		specs = append(specs,
			badgeSpec{
				target:      HoverCommandsButton,
				raw:         "/",
				hoverRaw:    " / commands ",
				baseStyle:   cmdStyle,
				hoverAccent: theme.Primary,
				padLeft:     1,
				padRight:    1,
			},
			badgeSpec{
				target:      HoverThemeButton,
				raw:         "◐",
				hoverRaw:    " ◐ theme: " + themeLabel + " ",
				baseStyle:   style.NewStyle().Foreground(theme.Primary),
				hoverAccent: theme.Primary,
				padLeft:     1,
				padRight:    1,
			},
		)
	}
	if showAutoBadge {
		autoStyle, autoHover, autoLabel := autoOffStyle, theme.TextMuted, " ↯ auto: off "
		if autoApprove {
			autoStyle, autoHover, autoLabel = autoOnStyle, theme.Secondary, " ↯ auto: on "
		}
		specs = append(specs, badgeSpec{
			target:      HoverAutoBadge,
			raw:         "↯",
			hoverRaw:    autoLabel,
			baseStyle:   autoStyle,
			hoverAccent: autoHover,
			padLeft:     1,
			padRight:    1,
		})
	}
	if showBadge {
		label := "off"
		switch effort {
		case "minimal":
			label = "min"
		case "low":
			label = "low"
		case "medium", "med":
			label = "med"
		case "high":
			label = "high"
		case "xhigh":
			label = "xhigh"
		case "max":
			label = "max"
		}

		iconStyle := borderStyle
		labelStyle := style.NewStyle().Foreground(theme.TextMuted)
		if label != "off" {
			if showThinking {
				iconStyle = style.NewStyle().Foreground(theme.Primary)
				labelStyle = style.NewStyle().Foreground(theme.Primary)
			} else {
				iconStyle = style.NewStyle().Foreground(theme.TextMuted)
			}
		}
		specs = append(specs, badgeSpec{
			target:      HoverReasoningBadge,
			raw:         "∴ " + label,
			hoverRaw:    " ∴ reasoning: " + label + " ",
			hoverAccent: theme.Primary,
			styled:      iconStyle.Render("∴") + " " + labelStyle.Render(label),
		})
	}

	rightParts := make([]rightPart, 0, len(specs))
	for _, spec := range specs {
		rightParts = append(rightParts, buildBadge(spec))
	}

	var statusStyled string
	var statusLen int
	if len(rightParts) > 0 {
		rawParts := make([]string, len(rightParts))
		styledParts := make([]string, len(rightParts))
		for i, part := range rightParts {
			rawParts[i] = part.raw
			styledParts[i] = part.styled
		}
		statusRaw := " " + strings.Join(rawParts, " · ")
		statusLen = style.CellWidth(statusRaw)
		statusStyled = " " + strings.Join(styledParts, borderStyle.Render(" · "))
	}

	if statusLen >= available {
		return borderStyle.Render(strings.Repeat("─", available)), nil
	}

	var branchStyled string
	var branchLen int
	var branchHit *Hitbox
	if len(gitBranch) > 0 && strings.TrimSpace(gitBranch[0]) != "" {
		b := strings.TrimSpace(style.SanitizeTerminalText(gitBranch[0]))
		if width < 70 && style.CellWidth(b) > 14 {
			b = style.TruncateCells(b, 14)
		}
		if b != "" {
			branchDisplay := "⎇ " + b
			if expandTooltips && hovered == HoverGitBranch {
				branchDisplay = "⎇ branch: " + b
				branchStyle = style.NewStyle().Foreground(theme.Primary).Bold(true)
			}
			branchRaw := "─── " + branchDisplay + " "
			branchLen = style.CellWidth(branchRaw)
			if available > branchLen+statusLen+4 {
				branchStyled = borderStyle.Render("─── ") + branchStyle.Render(branchDisplay) + " "
				if sepRow > 0 {
					startCol := 5 // 1-based after "─── "
					endCol := startCol + style.CellWidth(branchDisplay) - 1
					branchHit = &Hitbox{Target: HoverGitBranch, Row: sepRow, StartCol: startCol, EndCol: endCol}
				}
			} else {
				branchLen = 0
			}
		}
	}

	used := branchLen + statusLen
	if available <= used {
		branchStyled = ""
		branchLen = 0
		branchHit = nil
		used = statusLen
	}

	dashCount := max(1, available-used)
	dashes := borderStyle.Render(strings.Repeat("─", dashCount))

	var hitboxes []Hitbox
	if sepRow > 0 {
		if branchHit != nil {
			hitboxes = append(hitboxes, *branchHit)
		}
		// Compute exact 1-based column spans for each right-hand badge.
		// Left section takes branchLen + dashCount cells, followed by leading space (" ").
		col := branchLen + dashCount + 2
		for i, part := range rightParts {
			if i > 0 {
				col += 3 // " · "
			}
			w := max(1, style.CellWidth(part.raw))
			startCol := max(1, col-part.padLeft)
			endCol := min(available, col+w-1+part.padRight)
			hitboxes = append(hitboxes, Hitbox{
				Target:   part.target,
				Row:      sepRow,
				StartCol: startCol,
				EndCol:   endCol,
			})
			col += w
		}
	}

	return branchStyled + dashes + statusStyled, hitboxes
}

// FormatPromptSeparatorWithAuto formats the horizontal prompt separator with optional auto-approve, reasoning, and git branch indicators.
func FormatPromptSeparatorWithAuto(showThinking bool, reasoningEffort string, showAutoBadge, autoApprove bool, theme style.UITheme, width int, gitBranch ...string) string {
	line := formatPromptSeparatorLine(showThinking, reasoningEffort, showAutoBadge, autoApprove, theme, width, gitBranch...)
	if line == "" {
		return "\n"
	}
	return line + "\n"
}

// FormatStaticStatsContent combines spinner and stats text with styling.
// The spinner frame is placed first so it stays anchored at column 1 and never
// shifts horizontally when the elapsed timer grows from seconds to minutes.
func FormatStaticStatsContent(spinnerFrame string, statsText string, theme style.UITheme) string {
	spinnerFrame = style.SanitizeSingleLineANSI(spinnerFrame)
	statsText = style.SanitizeSingleLineANSI(statsText)
	if spinnerFrame == "" && statsText == "" {
		return ""
	}
	if spinnerFrame != "" {
		displayFrame := spinnerFrame
		if !strings.Contains(spinnerFrame, "\x1b[") {
			displayFrame = style.NewStyle().Foreground(theme.Highlight).Bold(true).Render(spinnerFrame)
		}
		if statsText != "" {
			return fmt.Sprintf("%s %s", displayFrame, statsText)
		}
		return displayFrame
	}
	return statsText
}
